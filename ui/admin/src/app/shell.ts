import { useSyncExternalStore } from "react";
import { createStore } from "./store";

// The command palette and the shortcut list are shell overlays any screen (or key) can open.
const palette = createStore(false);
const help = createStore(false);
export const usePalette = palette.use;
export const useHelp = help.use;
export const setPalette = (open: boolean) => palette.set(open);
export const setHelp = (open: boolean) => help.set(open);
export const togglePalette = () => palette.set(!palette.get());

// Match Stratum's drawer and detail-sheet breakpoint. A media query changes
// only when the layout flips, so ordinary resizing needs no React update.
const narrow = "(max-width: 900px)";
function subscribeViewport(onChange: () => void) {
  const media = window.matchMedia?.(narrow);
  media?.addEventListener("change", onChange);
  return () => media?.removeEventListener("change", onChange);
}

function smallViewport() {
  return window.matchMedia?.(narrow).matches ?? false;
}

export const useSmallScreen = () => useSyncExternalStore(subscribeViewport, smallViewport);
