import type { MouseEvent } from 'react'

/** A click dismisses only after activation of an enabled, non-disclosure nav row. */
export function dismissesOverlay(event: MouseEvent<HTMLElement>): boolean {
  const target = event.target
  if (!(target instanceof Element)) return false
  const row = target.closest('[data-nav-item]')
  return row !== null &&
    row.closest('[data-nav-overlay]') === event.currentTarget &&
    !row.matches('[aria-expanded], :disabled, [aria-disabled="true"], [data-disabled]')
}
