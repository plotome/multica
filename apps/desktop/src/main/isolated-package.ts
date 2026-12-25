/**
 * The app name of an isolated acceptance package, or null for every other
 * build. Such a package keeps its own user data and must not claim the
 * production URL protocol. The lock-only entry imports this file, so it must
 * not import anything.
 */
export function getIsolatedPackageName(app: { isPackaged: boolean; getName(): string }): string | null {
  if (!app.isPackaged) return null;
  const name = app.getName();
  return /^MulticaIsolated[A-Za-z0-9]+$/.test(name) ? name : null;
}
