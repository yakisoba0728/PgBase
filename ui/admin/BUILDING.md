# Admin bundle provenance

`dist/` is a checked-in production artifact. Its only supported source is the
locked dependency graph and the TypeScript source in this directory; fonts
(Pretendard) and icons come from npm packages, so the build fetches nothing else.
The build also cuts one Pretendard face holding exactly the characters in `src/`
(`pretendardInterfaceSubset` in `vite.config.ts`, using the `subset-font`
devDependency on the npm Pretendard variable font), so new interface text only
changes that face; the output is deterministic like the rest of `dist/`.

## Stratum and application code

The administrator uses [Stratum v0.6.2](https://github.com/yakisoba0728/Stratum/tree/v0.6.2).
`@yakihyuk0728/stratum-ui` is pinned in the lockfile. Its React components and
CSS ship with the embedded bundle, including the Apache 2.0 license at
`dist/licenses/stratum-ui.txt`. No second checkout or CDN is needed.

- `src/main.tsx` loads Stratum before PgBase styles and passes the selected
  language to its locale provider. The aliases in `src/styles/tokens.css`
  let application layouts follow the same light and dark palettes.
- `src/components` adapts inputs, actions, dialogs, menus and feedback to
  PgBase forms, focus management and translations. Keep record virtualization,
  editing, session handling and server operations in the application.
- `src/app/router.tsx` loads the requested form or authenticated screen on
  demand. The extension registry is available before the shell loads, so
  injected scripts can still call `window.pgbaseAdmin.registerScreen`.
- The Vite build groups React and Stratum into separate chunks. When upgrading
  Stratum, check both themes, English and Korean, the desktop rail, mobile
  drawer and keyboard focus across dialogs and side panels.

## Reproducing the bundle

Run `npm ci --ignore-scripts` followed by `npm run verify:dist` from `ui/admin`
in PowerShell, cmd.exe or a POSIX shell. The command rebuilds the bundle
(Vite empties `dist/` first) and lists modified, deleted or untracked assets
relative to the Git index. Stage intentional bundle changes before verifying. Release
automation should use the same command. The Docker image builds the same output
from `package.json`, `package-lock.json`, `index.html`, `tsconfig*.json`,
`vite.config.ts` and `src/`.

## Browser tests

`npm run test:e2e` runs the Playwright suite in `e2e/` against real servers,
as configured in `.github/workflows/e2e.yml`. Use disposable databases and
separate origins for all three server fixtures.

- `browser-contracts-chromium` exercises browser behavior with local test
  fixtures and needs no administrator credentials.
- `onboarding-chromium` (`e2e/onboarding`) needs an instance with no
  administrator at `PGBASE_ONBOARDING_BROWSER_BASE_URL` and its
  `PGBASE_SETUP_TOKEN`.
- `authenticated-chromium` (`e2e/authenticated`) runs only when
  `PGBASE_AUTHENTICATED_BROWSER_BASE_URL` is set. It must be a different
  backend whose administrator is `PGBASE_ADMIN_EMAIL` / `PGBASE_ADMIN_PASSWORD`.
  Specs create uniquely named collections, so reruns against one backend work.
- `managed-backups-chromium` runs when `PGBASE_MANAGED_BACKUP_BROWSER_BASE_URL`
  is set. This third instance uses the same administrator credentials, local
  files, a writable backup directory and PostgreSQL client tools including
  `pg_dump` and `pg_restore`. The test replaces its active database and file
  store through a real restore.
- `PGBASE_BROWSER_SMOKE_ENGINES=firefox,webkit` adds optional smoke runs.
  Install the corresponding browsers and configure all three fixtures first.

Install Chromium once with `npx playwright install chromium`. Use
`npm run test:e2e -- --workers=1` to run one browser worker at a time.
