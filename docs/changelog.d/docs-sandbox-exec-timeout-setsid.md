### Fixed

- **Managed sandbox docs: the `EXEC` timeout when a process outside the group holds the output** (see #859,
  `docs/managed-sandbox.md`, `internal/platform/mcp/tools_client.go`; text only). When a process that left the
  command's process group (`setsid`, `setpgid`, for example a command under `timeout` in a shell line) keeps the
  command's stdout or stderr open, the call answers 504 at the timeout plus 5 s (`execKillGrace`), and that 504 has no
  `errors.details`; the process that left the group goes on running as before. The `EXEC` row and the kill paragraph of
  section 3.1 and the MCP `exec_in_sandbox` tool description now say so.
