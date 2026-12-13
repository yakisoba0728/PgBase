import { expect, it } from "vitest";

function ambiguousModules(paths: string[]): string[][] {
  const modules = new Map<string, string>();
  const collisions: string[][] = [];
  for (const path of paths) {
    const name = path.toLowerCase().replace(/\.[cm]?[jt]sx?$/, "");
    // An import can resolve to either a file or a directory's index module.
    const aliases = name.endsWith("/index") ? [name, name.slice(0, -6)] : [name];
    for (const alias of aliases) {
      const previous = modules.get(alias);
      if (previous) collisions.push([previous, path]);
      modules.set(alias, path);
    }
  }
  return collisions;
}

it("recognizes case-insensitive file and directory index collisions", () => {
  const pair = ["../RecordImport.tsx", "../recordImport.ts"];
  const directory = ["../forms.ts", "../Forms/index.tsx"];
  expect(ambiguousModules([...pair, ...directory])).toEqual([pair, directory]);
});

it("keeps extensionless imports unambiguous on case-insensitive filesystems", () => {
  const paths = Object.keys(import.meta.glob("../**/*.{ts,tsx,mts,js,jsx,mjs}"));
  expect(paths.length).toBeGreaterThan(0);
  expect(ambiguousModules(paths)).toEqual([]);
});
