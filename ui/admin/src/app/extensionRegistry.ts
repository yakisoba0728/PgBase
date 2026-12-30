import { createStore } from "./store";

interface ExtensionScreen {
  id: string;
  label: string;
  /** Accepted for the documented call shape; the screen always lives at /admin/ext/{id}. */
  path?: string;
  /** Renders into the container; may return a cleanup function. */
  mount: (container: HTMLElement) => void | (() => void);
}

declare global {
  interface Window {
    pgbaseAdmin: { registerScreen: (screen: ExtensionScreen) => void };
  }
}

const store = createStore<ExtensionScreen[]>([]);
export const useExtensionScreens = store.use;

export function registerScreen(screen: ExtensionScreen): void {
  if (!screen || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(screen.id)) throw new TypeError("pgbaseAdmin: id must be letters, digits, dashes or underscores");
  if (typeof screen.label !== "string" || !screen.label) throw new TypeError("pgbaseAdmin: label is required");
  if (typeof screen.mount !== "function") throw new TypeError("pgbaseAdmin: mount must be a function");
  if (store.get().some((existing) => existing.id === screen.id)) throw new Error(`pgbaseAdmin: screen "${screen.id}" is already registered`);
  store.set([...store.get(), { id: screen.id, label: screen.label, mount: screen.mount }]);
}
