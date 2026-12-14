import assert from "node:assert/strict";
import test from "node:test";
import { measure } from "./go-coverage.mjs";

const agent = "example.com/cti/cmd/agent";
const worker = "example.com/cti/cmd/worker";
const block = (pkg, span, count, hits) => `${pkg}/main.go:${span} ${count} ${hits}`;
const profile = (...blocks) => ["mode: atomic", ...blocks, ""].join("\n");

test("counts statements, not blocks or hits, separately for each package", () => {
  const rows = measure(profile(
    block(agent, "1.1,1.8", 900, 42),
    block(agent, "2.1,2.8", 100, 0),
    block(worker, "1.1,1.8", 8999, 9),
    block(worker, "2.1,2.8", 1001, 0),
  ), [agent, worker]);
  assert.deepEqual(rows, [
    { name: agent, covered: 900, total: 1000, pass: true },
    { name: worker, covered: 8999, total: 10000, pass: false },
  ]);
});

test("fails closed on missing, malformed and duplicate coverage", () => {
  const row = block(agent, "1.1,1.8", 1, 1);
  assert.throws(() => measure(profile(row), [agent, worker]), /no statements/);
  assert.throws(() => measure(profile(row), [worker]), /unexpected package/);
  assert.throws(() => measure(profile(row, row), [agent]), /duplicate/);
  assert.throws(() => measure(profile("invalid"), [agent]), /malformed/);
  assert.throws(() => measure("mode: set", [agent]), /atomic/);
  assert.throws(() => measure(profile(row), []), /non-empty/);
});
