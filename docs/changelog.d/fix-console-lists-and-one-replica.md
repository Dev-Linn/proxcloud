### Changed

- **The create forms say what one replica means** (#1179). Beside **High availability** of a Kubernetes cluster and
  **Replicas** of a database, one line says when a single replica is away: when its platform machine stops, and when a
  platform upgrade replaces that machine, with the times that were measured and a link to **What stops when**.
- **What customers notice** of a platform upgrade has a line for load balancers and servers (not touched) and says how
  long new requests to object storage can fail: 1.8 to 17 seconds in upgrades on test sites (#1179).

### Fixed

- **Nothing in a list is drawn over the next column** (#1208). In a window of 1280 pixels a server's flavor and
  addresses, the version of a Kubernetes cluster with **Upgrade available**, **Needs attention** and other marks ran into
  the column beside them; they wrap now. The columns with the buttons of certificates, DNS zones, file shares and sandbox
  API keys, and in the operator console of bills, bank transfers, validations and organization SSO, have room for their buttons,
  and a long file name of a transfer's proof ends in dots. Their column **Submitted** is called
  **Reported** now, a word that fits.
- **"The sign-in rules could not be checked just now" has a button Try again** (#721), and its title no longer says that
  single sign-on is required.
- **Texts** (#721). The billing page says that no credit is left, where it said that funds keep resources running. The
  operator's suspension page says what a suspension stops. The servers guide says how to use an image with a desktop. The
  MCP tool `create_database` names the fields it requires, and `list_kubernetes_clusters` and
  `set_kubernetes_node_groups` say when the old workers of a node group that moved are deleted.
