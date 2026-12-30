/**
 * Places a top-layer panel below its anchor when there is room, otherwise above.
 * Used by the grid peek and date picker, whose anchors are owned by the caller.
 */
export function placeNear(panel: HTMLElement, anchor: DOMRect, width: number) {
  const style = panel.style;
  const room = { below: window.innerHeight - anchor.bottom - 12, above: anchor.top - 12 };
  const below = room.below > 260 || room.below >= room.above;
  style.top = below ? `${anchor.bottom + 4}px` : "";
  style.bottom = below ? "" : `${window.innerHeight - anchor.top + 4}px`;
  // The open/close shift moves away from the anchor (overlays.css).
  panel.dataset.side = below ? "below" : "above";
  // Scales open from the corner nearest the anchor.
  style.transformOrigin = `left ${below ? "top" : "bottom"}`;
  // Never past the viewport edge: the panel scrolls instead.
  style.maxHeight = `${Math.max(120, below ? room.below : room.above)}px`;
  style.left = `${Math.max(8, Math.min(anchor.left, window.innerWidth - width - 8))}px`;
}
