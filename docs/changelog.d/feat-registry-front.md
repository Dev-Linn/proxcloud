### Added

- **The front of the platform's container registry** (`internal/registryfront`, `sandbox-proxy registry-front`), a part of the
  registry of each project's own. It stands before Zot in the same pod and holds what Zot cannot:
  - a quota per project, byte by byte: images, layers without an image and unfinished uploads count, a running upload is cut at
    the limit, and Docker prints why. One project at its limit does not stop another one's pushes. Each file and directory
    counts 16 KiB more than its bytes, so empty uploads and long names cannot use up the volume either, and a write to an
    upload that nobody opened is refused before Zot makes a repository for it; the page and the bill have the bytes alone;
  - free space on the volume: below 10 % no push begins to a repository that had none in the last hour, and one that runs may go
    on; below 5 % every push is refused and running uploads are cut. Pulls go on;
  - at most 8 writes of one project at a time; more of them wait;
  - the border between projects, a second time beside Zot's own check, and the places that are the platform's: repositories below
    `functions/` and tags that begin with `proxcloud-`.
- **Nothing changes on a site that updates.** No chart runs the front yet, and the other modes of `sandbox-proxy` are as they
  were. No setting, address, machine or Proxmox permission is needed.
