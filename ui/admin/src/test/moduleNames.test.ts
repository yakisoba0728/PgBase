import { expect, it } from "vitest";

it("keeps extensionless imports unambiguous on case-insensitive filesystems", () => {
  // A .ts file wins over a .tsx file even when only the latter matches the import's case.
  const modules = new Map<string, string>();
  const collisions: string[][] = [];
  for (const path of Object.keys(import.meta.glob("../**/*.{ts,tsx}"))) {
    const name = path.toLowerCase().replace(/\.tsx?$/, "");
    const previous = modules.get(name);
    if (previous) collisions.push([previous, path]);
    modules.set(name, path);
  }
  expect(modules.size).toBeGreaterThan(0);
  expect(collisions).toEqual([]);
});
