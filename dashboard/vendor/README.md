The layout, Page, menu, modal and UI primitives come from Vue Vben Admin
v5.7.0 (commit 63a38dce49ba109f61607994e21ba921d8e970e9) and retain the
upstream MIT license. The dashboard builds the required source packages
in its pnpm workspace.

- `layout-ui/src/page` mirrors the Page component from upstream
  `packages/effects/common-ui`.
- `menu-ui` and `popup-ui` contain the sidebar and modal source used by
  the manager. The manager adds accessible labels and keyboard handling
  to the components it uses.
- Resource views, forms, session handling and API calls live under
  `dashboard/src`.
