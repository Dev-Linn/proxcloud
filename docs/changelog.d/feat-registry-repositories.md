### Added

- **A project's repositories, tags and usage in the container registry** (`internal/platform/project/registry.go`): `GET
  /api/v1/project/{id}/registry` with the host, the usage and the quota, `GET .../registry/repositories` and `GET
  .../registry/tags`, which also names the functions that need an image. `DELETE .../registry/tags` deletes a tag, and the
  image with everything inside it when no other tag names it. An image that a function runs or can be rolled back to is
  refused with the function's name. If the registry fails on the way, the answer says so and the portal finishes the delete
  ([details](docs/api.md)). The page **Container registry** says what became of the image: deleted, kept because something
  else needs it, or still to be deleted.
- **What a project has stored is billed per GB-hour**, as resource type `registry`, on one line that follows the size. The
  time with nothing stored or without a price costs nothing, and an hour whose charge runs late or was missed is billed at the
  size it had. A separate rating service (`PROXCLOUD_BILLING_PROVIDER=external`) is sent the line like a bucket's, and must
  know the fields `past`, `variableRate`, `unobserved` and `skipInterval` ([details](docs/billing.md)). The seed's price for
  new sites is 0.10 USD per GB-month. The new job `registryUsage` reads the usage every 5 minutes; while a registry does not
  answer, the last value goes on.
- **Deleting a project deletes its images** and ends the line on the bill. All its access tokens go first, those made with
  **Use in cluster** too. While its registry cannot be reached, and for 6 minutes after the project was last enabled, the
  project stays in deletion and the next sweep looks again.
- **Nothing changes on a site that updates.** No release builds the registry yet, so the routes answer that the project has
  none, nothing is read and nothing is billed. The update adds no price to an existing plan. Once a registry exists without
  a price, **Catalog and pricing** in Platform setup says so.
