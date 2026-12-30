import { vi } from "vitest";

/** jsdom does not evaluate the media query used by Stratum's shell and split panes. */
export function setViewport(width: number) {
  vi.stubGlobal("innerWidth", width);
  vi.stubGlobal("matchMedia", (media: string) => ({
    media,
    matches: media === "(max-width: 900px)" && width <= 900,
    addEventListener() {},
    removeEventListener() {},
  }));
}
