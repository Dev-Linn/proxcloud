### Fixed

- **Customer console: the page of a deleted server or security group** (#1272) loaded for ever, or kept showing the old
  data although the API had answered that the resource is gone. It now shows the API's error once the page has asked
  again, and the page of a server that was being created then stops asking. Two cases can still show the old page: Back
  within 15 seconds after it was loaded, and Back or a reconnect while the API fails with another error.
  `web/client/src/pages/servers/ServerDetailPage.tsx`, `web/client/src/pages/network/SecurityGroupDetailPage.tsx`,
  `web/client/src/lib/hooks.ts`.
