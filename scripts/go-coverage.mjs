import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const target = 90;

/** Count Go statements by package, without rounding before the comparison. */
export function measure(profile, packages) {
  const [header, ...lines] = profile.trimEnd().split(/\r?\n/);
  if (header !== "mode: atomic") {
    throw new Error("expected an atomic Go coverage profile from the race suite");
  }
  if (!packages.length || new Set(packages).size !== packages.length) {
    throw new Error("expected a non-empty list of distinct Go packages");
  }
  const totals = new Map(packages.map((name) => [name, { covered: 0, total: 0 }]));
  const seen = new Set();
  for (const line of lines) {
    const match = /^(\S+):(\d+\.\d+,\d+\.\d+) (\d+) (\d+)$/.exec(line);
    if (!match) throw new Error("malformed Go coverage profile block");
    const [, file, span, statements, count] = match;
    const key = `${file}:${span}`;
    if (seen.has(key)) throw new Error("duplicate Go coverage profile block");
    seen.add(key);
    const name = file.slice(0, file.lastIndexOf("/"));
    const entry = totals.get(name);
    if (!entry) throw new Error(`unexpected package in coverage profile: ${name}`);
    const n = Number(statements);
    const hits = Number(count);
    if (!Number.isSafeInteger(n) || !Number.isSafeInteger(hits)) {
      throw new Error("invalid Go coverage profile counters");
    }
    entry.total += n;
    if (hits > 0) entry.covered += n;
  }
  return packages.map((name) => {
    const { covered, total } = totals.get(name);
    if (total === 0) throw new Error(`no statements reported for ${name}`);
    return { name, covered, total, pass: covered * 100 >= target * total };
  });
}

function main([file, ...packages]) {
  try {
    if (!file) throw new Error("usage: node scripts/go-coverage.mjs PROFILE PACKAGE...");
    const results = measure(readFileSync(file, "utf8"), packages);
    for (const { name, covered, total, pass } of results) {
      const percent = ((covered * 100) / total).toFixed(2);
      console.log(`${pass ? "PASS" : "FAIL"} ${name}: ${covered}/${total} (${percent}%)`);
    }
    if (results.some(({ pass }) => !pass)) {
      console.error(`Each Go package must cover at least ${target}% of its statements.`);
      process.exitCode = 1;
    }
  } catch (err) {
    console.error(err.message);
    process.exitCode = 1;
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main(process.argv.slice(2));
}
