"use strict";

// Adapted from dc-tec/openbao-observability (Apache-2.0) for this release strategy.

const assert = require("node:assert/strict");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");

const candidate = path.resolve(".release-please-candidate");
const dist = path.join(candidate, "dist");
const fixture = path.join(__dirname, "fixture.cjs");
const action = fs.readFileSync(path.join(candidate, "action.yml"), "utf8");
const workflow = fs.readFileSync(".github/workflows/release-please.yml", "utf8");
const revision = execFileSync("git", ["-C", candidate, "rev-parse", "HEAD"], {
  encoding: "utf8",
}).trim();

assert.match(action, /using:\s*['"]?node24['"]?\s+main:\s*['"]?dist\/index\.js['"]?/);
assert.equal(process.versions.node.split(".")[0], "24");
assert.ok(workflow.includes("uses: googleapis/release-please-action@" + revision));

assert.match(workflow, /^\s+skip-github-release: true\s*$/m);
const pins = fs.readFileSync(".ci/versions.yaml", "utf8");
assert.equal(pins.match(/^ +releasePlease: ([0-9a-f]{40})$/m)?.[1], revision);

// Pass no runner environment or Git credentials. Keep the action's command
// output inside this process. Only print the fixture's checked summary.
const output = execFileSync(process.execPath, [
  "--permission",
  "--allow-fs-read=" + fixture,
  "--allow-fs-read=" + dist,
  "--allow-fs-read=" + path.resolve("release-please-config.json"),
  "--require", fixture, path.join(dist, "index.js"),
], { env: {}, encoding: "utf8", timeout: 60000 });
const receipt = output.split("\n").find(line => line.startsWith("PASS "));
assert.ok(receipt, "The synthetic API assertions did not run");
const result = JSON.parse(receipt.slice(5));
assert.ok(output.includes("::set-output name=prs_created::true"));
assert.ok(!output.includes("::set-output name=releases_created::true"));
console.log("Verified release-please-action", revision, JSON.stringify(result));
