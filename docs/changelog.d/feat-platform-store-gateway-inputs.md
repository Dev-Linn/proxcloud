### Changed

- **Managed services: S3 gateway declarations.** The platform checks the gateway chart pin and requires a
  separate namespace and a later deployment wave than both object stores. A declaration alone does not select
  the gateway. The shipped bill of materials, installation settings and running services are unchanged.
