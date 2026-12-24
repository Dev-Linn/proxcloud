# How we would like patches made

## Size and scope of a fix
- Fix the root cause once, in the shared code: the authorizer, the policy, the repository or the helper that every
  caller goes through, not each handler that reaches it. No refactoring beyond that, and no new dependency.
- A denied request answers as the neighbouring code does: where a missing resource answers 404, a forbidden one
  answers the same 404, so that the answer does not say whether the id exists.
- No change to the database schema, the configuration contract or the public API unless the fix cannot be made
  without it. If it must, say so at the top of the patch.

## Code style
- Go formatted with `gofmt`; `go vet ./...` stays clean. The consoles pass `npm run lint` and `npm run build`.
- Follow the file being changed: its names, its error handling, its comment style. Comments say why, in a line or two.
- Money is decimal (`pkg/money`), never a float.

## Tests
- Add a regression test that fails before the fix and passes after it, in the `_test.go` file next to the code. A
  test that needs PostgreSQL goes in `test/integration/` behind the `integration` build tag.
- Add a positive control next to each denial, so that a fix which refuses everything does not pass.
- `go test ./...` must pass.

## Branch and commit message
- Against `main`. A maintainer moves the fix to the release branch of the current release.
- Conventional Commits subject: `fix(<area>): what changed`, for example `fix(auth): ...`.
- A change of the product carries a change log fragment `docs/changelog.d/<slug>.md` with a `### Security` section,
  written as it will read in `CHANGELOG.md`. Do not edit `CHANGELOG.md` itself.
