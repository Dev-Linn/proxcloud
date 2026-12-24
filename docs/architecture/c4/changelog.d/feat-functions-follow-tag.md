## 2026-12-24: functions: a member can let a function follow a tag

**What changed**
- `PATCH /api/v1/project/{id}/functions/{fn}` takes `imageFollow` (`internal/platform/project/cloud_function_follow.go`),
  and the customer console has the switch. The job `functionFollow` and its relation to the public registries exist since
  v0.17.0; until now nothing could put them to use.
- The choice is made for the image that serves and is checked again under the record's lock. An update cannot bring another
  image or registry credentials while a tag is followed, unless it pauses or ends the following.
- The planner (`TagSync`) compares only with a pinned image. A function deployed by tag is deployed by digest once, also when
  the followed tag names the image it already runs.

**Why**
- A deployment that fails leaves the old image. A tag chosen together with a new repository would then be read in the old
  one, so the two do not go in one request. Nor does any other change that deploys: the choice is stored with the claim, and
  would outlive an update that is answered with an error.
- An image by tag is pulled again at each start. Until it is pinned, the tag of the deployment decides what a cold start
  runs, not the followed one.

**Diagrams updated:** c1-context.md (the relation to the public registries is in use), c3-components.md (the row "Functions,
portal side")
