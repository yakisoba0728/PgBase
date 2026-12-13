import { execFileSync } from "node:child_process";

// Compare with the index so a developer can stage a rebuilt bundle and
// verify it before committing. On CI the index is the checked-out commit.
// Invoke Git directly so the same check works with cmd.exe and POSIX shells.
const changed = execFileSync(
  "git",
  ["ls-files", "--modified", "--others", "--exclude-standard", "--", "dist/"],
  { cwd: new URL(".", import.meta.url), encoding: "utf8" },
);
if (changed) {
  console.error("The rebuilt admin bundle differs from the Git index:");
  process.stderr.write(changed);
  process.exitCode = 1;
}
