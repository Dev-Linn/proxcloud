import { useSyncExternalStore } from "react";

const MOBILE_BREAKPOINT = 768;

function subscribe(onChange: () => void) {
  const mql = window.matchMedia(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`);
  mql.addEventListener("change", onChange);
  return () => mql.removeEventListener("change", onChange);
}

/**
 * useIsMobile — returns true when viewport width < 768px.
 *
 * Used by primitives that switch presentation between desktop and mobile
 * (e.g. Command's CommandDialog renders inline on desktop, sheet-style on
 * mobile). Consumers can also use it directly.
 */
export function useIsMobile(): boolean {
  return useSyncExternalStore(subscribe, () => window.innerWidth < MOBILE_BREAKPOINT);
}
