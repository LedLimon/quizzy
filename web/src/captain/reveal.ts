// A stable ref scrolls only when controls appear, never while the captain types.
export function reveal(element: HTMLElement | null) {
  element?.scrollIntoView({ block: 'nearest' });
}
