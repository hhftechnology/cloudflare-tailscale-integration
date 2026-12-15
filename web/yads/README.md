# Yet Another Design System

Registry sources pinned to [Nathan Sanders' YADS at f921bb14](https://github.com/nathan-sanders/yet-another-design-system/tree/f921bb14cc083980e1c6474af7c770809915e3ac). The MIT license is included here and in the production assets.

Registry entries are theme, button, badge, input, field, checkbox, dialog, select, banner, AppShell, SideNav, MobileNav, NavItem, TopBar and Skeleton plus their recursive registry dependencies. Files preserve the upstream src directory structure. Update from the upstream registry as a unit. Keep the token layer untouched. The dashboard selects the documented Stone neutral ramp, soft radius and Blue primary using HTML data attributes. Application routing and loading composition live in src.

Local compatibility fixes against that pin are limited to the Nav components, styles, and viewport detection (activation, breakpoint dismissal, accessible names, rail sizing, selected groups, and safe-area padding), Drawer positioning (snap-point offset), and ResizeHandle pointer tracking. Recheck these patches on upstream upgrades and drop them once the upstream source includes equivalent fixes.
