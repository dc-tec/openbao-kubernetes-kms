#!/usr/bin/env python3
"""Check DCO trailers for every commit in an exact pull-request range."""

import re
import subprocess
import sys


def git(*args, **kwargs):
    return subprocess.check_output(["git", *args], text=True, **kwargs)


def signed_off(author_name, author_email, message):
    # Let Git distinguish the trailer block from text quoted in the body.
    trailers = git("interpret-trailers", "--no-divider", "--parse", input=message)
    for line in trailers.splitlines():
        match = re.fullmatch(
            r"Signed-off-by: ([^<>\r\n]+) <([^<>\s]+@[^<>\s]+)>", line, re.I
        )
        if not match:
            continue
        name, email = (value.strip() for value in match.groups())
        if name == author_name and email.casefold() == author_email.casefold():
            return True
        # Dependabot signs with its support address rather than its author
        # noreply address. Keep this exception limited to that bot identity.
        if (
            author_name == name == "dependabot[bot]"
            and author_email == "49699333+dependabot[bot]@users.noreply.github.com"
            and email == "support@github.com"
        ):
            return True
    return False


def check_range(base, head):
    for value in (base, head):
        if not re.fullmatch(r"[0-9a-f]{40}", value):
            raise ValueError("base and head must be full commit SHAs")
        git("rev-parse", "--verify", f"{value}^{{commit}}")
    commits = git("rev-list", "--reverse", f"{base}..{head}").splitlines()
    if not commits:
        raise ValueError("the pull-request commit range is empty")
    failed = []
    for commit in commits:
        name, email, message = git(
            "show", "-s", "--format=%an%x00%ae%x00%B", commit
        ).split("\0", 2)
        if not signed_off(name, email, message):
            failed.append(commit)
    if failed:
        raise ValueError("missing author DCO sign-off: " + ", ".join(failed))
    return len(commits)


if __name__ == "__main__":
    try:
        if len(sys.argv) != 3:
            raise ValueError("usage: check_dco.py BASE_SHA HEAD_SHA")
        count = check_range(*sys.argv[1:])
    except (ValueError, subprocess.CalledProcessError) as error:
        print(f"DCO check failed: {error}", file=sys.stderr)
        sys.exit(1)
    print(f"DCO sign-offs verified for all {count} pull-request commits")
