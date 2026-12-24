### Fixed

- **Customer console: the page of a deleted server or security group** (#1272) loaded for ever, or kept showing the old
  data although the API had answered that the resource is gone. It now shows the API's error once the page has asked
  again; for up to 15 seconds after it was loaded, Back can still show the old page.
  `web/client/src/pages/servers/ServerDetailPage.tsx`, `web/client/src/pages/network/SecurityGroupDetailPage.tsx`.
