import { Children, isValidElement } from 'react'
import type { ReactNode } from 'react'
import type { LucideIcon } from 'lucide-react'

/**
 * The row the user is currently on, found in the tree the sheet was given.
 *
 * The trigger names where you are, and the sheet already knows: exactly one
 * `NavItem` in it carries `selected`. Reading it from there rather than making
 * the caller pass the same fact twice is what keeps the pill from disagreeing
 * with the list — a nav that says "Home" while Inbox is highlighted is a bug
 * nobody would write on purpose, and a duplicated prop is how it happens.
 *
 * Walks `SideNav.Section`, `SideNav.Group` and fragments alike by recursing
 * through `children`, and stops at the first match.
 */
type SelectedRow = { identity: string; label?: string; icon?: LucideIcon }

export function findSelected(node: ReactNode, parentKeys: string[] = []): SelectedRow | null {
  let found: SelectedRow | null = null
  Children.forEach(node, (child, index) => {
    if (found || !isValidElement(child)) return
    const props = child.props as {
      selected?: boolean
      children?: ReactNode
      startIcon?: LucideIcon
      href?: string
      id?: string
    }
    const key = child.key ?? props.id ?? props.href
    const keys = [...parentKeys, key === undefined ? `index:${index}` : `key:${key}`]
    if (props.selected === true) {
      found = {
        identity: JSON.stringify([keys, props.href, props.id]),
        // Only a string is usable as a trigger label; anything richer is the
        // caller's own composition and cannot be flattened honestly.
        label: typeof props.children === 'string' ? props.children : undefined,
        icon: props.startIcon,
      }
      return
    }
    if (props.children != null) {
      const deeper = findSelected(props.children, keys)
      if (deeper) found = deeper
    }
  })
  return found
}
