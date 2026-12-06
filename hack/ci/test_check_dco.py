"""DCO parser and complete-history rejection tests using temporary Git data."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from check_dco import check_range, signed_off


NAME = "Test Contributor"
EMAIL = "contributor@example.test"
SIGNOFF = f"Signed-off-by: {NAME} <{EMAIL}>"


class TrailerTests(unittest.TestCase):
    def test_accepts_author_trailer(self):
        self.assertTrue(signed_off(NAME, EMAIL, f"Subject\n\n{SIGNOFF}\n"))

    def test_accepts_signoff_after_dependabot_metadata_separator(self):
        message = (
            "Subject\n\nDependency update.\n\n---\nupdated-dependencies:\n"
            "- dependency-name: example/action\n...\n\n"
            "Signed-off-by: dependabot[bot] <support@github.com>\n"
        )
        self.assertTrue(signed_off(
            "dependabot[bot]",
            "49699333+dependabot[bot]@users.noreply.github.com",
            message,
        ))

    def test_accepts_multiple_trailers(self):
        message = f"Subject\n\nReviewed-by: Reviewer <review@example.test>\n{SIGNOFF}\n"
        self.assertTrue(signed_off(NAME, EMAIL, message))

    def test_rejects_missing_malformed_body_and_wrong_author(self):
        for message in (
            "Subject\n",
            "Subject\n\nSigned-off-by: Test Contributor\n",
            "Subject\n\nSigned-off-by: <contributor@example.test>\n",
            f"Subject\n\n{SIGNOFF}\n\nThis body text follows the quote.\n",
            "Subject\n\nSigned-off-by: Other Person <other@example.test>\n",
            f"Subject\n\nSigned-off-by: Other Person <{EMAIL}>\n",
        ):
            with self.subTest(message=message):
                self.assertFalse(signed_off(NAME, EMAIL, message))

    def test_dependabot_exception_requires_exact_bot_identity(self):
        message = "Subject\n\nSigned-off-by: dependabot[bot] <support@github.com>\n"
        email = "49699333+dependabot[bot]@users.noreply.github.com"
        self.assertTrue(signed_off("dependabot[bot]", email, message))
        self.assertFalse(signed_off("dependabot[bot]", EMAIL, message))
        self.assertFalse(signed_off(NAME, email, message))


class HistoryTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.previous = Path.cwd()
        os.chdir(self.directory.name)
        self.addCleanup(os.chdir, self.previous)
        self.git("init", "-q")
        self.git("config", "user.name", NAME)
        self.git("config", "user.email", EMAIL)
        self.git("config", "commit.gpgsign", "false")
        self.base = self.commit("Base")

    def git(self, *args):
        return subprocess.check_output(["git", *args], text=True).strip()

    def commit(self, message):
        self.git("-c", "core.hooksPath=/dev/null", "commit", "-q", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")

    def test_checks_every_commit_including_unsigned_earlier_commit(self):
        bad = self.commit("Missing sign-off")
        head = self.commit(f"Signed tip\n\n{SIGNOFF}")
        with self.assertRaisesRegex(ValueError, bad):
            check_range(self.base, head)

    def test_accepts_complete_signed_range(self):
        self.commit(f"First\n\n{SIGNOFF}")
        head = self.commit(f"Second\n\n{SIGNOFF}")
        self.assertEqual(check_range(self.base, head), 2)

    def test_rejects_empty_range_and_invalid_refs(self):
        with self.assertRaisesRegex(ValueError, "empty"):
            check_range(self.base, self.base)
        with self.assertRaises(ValueError):
            check_range("--all", self.base)
        with self.assertRaises(subprocess.CalledProcessError):
            check_range(self.base, "f" * 40)


if __name__ == "__main__":
    unittest.main()
