### Fixed

- **Customer console: the page of a deleted server or security group** (#TBD) loaded for ever, or came back from the
  browser's cache as if the resource were still there. It now shows the API's error.
  `web/client/src/pages/servers/ServerDetailPage.tsx`, `web/client/src/pages/network/SecurityGroupDetailPage.tsx`.
