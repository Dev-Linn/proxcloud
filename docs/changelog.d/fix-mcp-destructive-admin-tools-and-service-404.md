### Fixed

- **Admin MCP tools that replace a stored document are marked destructive, and an unknown cloud provider answers `404`**
  (#892). Every write tool whose handler deletes or overwrites stored keys so an omitted field is lost now carries
  `destructiveHint: true` (and `idempotentHint: true`): `update_platform_configuration`, `update_billing_configuration`,
  `set_provider_default_quota`, `set_provider_features`, `set_project_quota`, `set_project_public_networks`,
  `update_price_plan`, `update_price_plan_rule`, `update_image_category`, `update_image_group`,
  `update_flavor_category`, `update_instance_metadata_option`, `update_message_template`, `update_tax`,
  `update_menu_item`, `update_savings_plan`, `update_promotion_code`, `update_price_adjustment_rule`,
  `update_integration`, `update_project`, and the customer whole-set tools `set_database_parameters` alongside
  `set_kubernetes_node_groups`, `set_database_access` and `set_dns_record`; their descriptions say an omitted field is
  removed. A registry test classifies every write tool by handler behaviour, and the MCP reference page lists the
  replacing tools. `GET /api/v1/admin/service/{id}` for an unknown id answers HTTP `404` with
  `errors.code 404` and the same `Cloud provider is not found. Please contact support.` message, as the neighbouring
  admin reads do, where it answered HTTP `400` with `errors.code 404`. The MCP reference page lists the destructive
  replace tools.
