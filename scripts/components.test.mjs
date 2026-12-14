import test from "node:test";
import assert from "node:assert/strict";
import { newer, version } from "./components.mjs";
test("updater accepts stable versions and rejects downgrades and unsafe tags", () => {
  assert.equal(version({ tag_name: "v1.106.5" }, "v"), "1.106.5");
  assert.equal(newer("1.106.10", "1.106.9"), true);
  assert.equal(newer("2026.9.1", "2026.12.0"), false);
  assert.equal(newer("1.0.0", "1.0.0"), false);
  for (const tag of ["v1.0.0-rc.1", "1.2.3", "v1.0.0;echo", "v../x"])
    assert.throws(() => version({ tag_name: tag }, "v"));
  assert.throws(() => version({ tag_name: "v1.0.0", prerelease: true }, "v"));
});
