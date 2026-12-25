### Upgrade notes

- **Load balancers keep serving their certificates through the update.** Certificates cause no push, none has to be
  uploaded again, and a site that does nothing keeps serving as it did. The one reload after the update has another
  reason (See #1211), and until it comes each certificate reads as in service, which it is. One thing is new to see: a
  load balancer with one of its two appliances down or waiting reads *Confirmed on some appliances* beside each
  certificate it uses.
- **After a return to an older version with the backup the upgrade took, the certificates are those of that day**, and
  the next change of a load balancer puts them into service. Have the current ones ready and upload them first when
  some were replaced since.

### Added

- **An uploaded certificate can be replaced under the same id**: **Replace** on the *Certificates* page, or `PUT
  /api/v1/project/{id}/certificates/{certId}`. No listener is edited: every load balancer that uses it takes the new
  one in one reload per appliance, the standby first. An expired certificate, one that is not valid yet and an
  authority's own are refused, and a name that would be lost has to be accepted (`acceptLostNames: true` with the
  `generation` the answer names, so that nobody accepts the loss of a name that came since). An appliance that is
  stopped, busy or fails its reload is tried again for two minutes; after that, sending the same files again,
  or saving any change of the load balancer, starts another round (`internal/platform/project/cloud_lb_certs.go`,
  [docs/api.md](docs/api.md)).
- **A certificate says where it was seen in service** (`places` in the API, *Used by* on the page), per appliance: a
  pair whose standby has the new certificate and whose active appliance still has the old one reads `PARTIAL`, not
  done.
- A listener can name a certificate that is still being issued: it waits, and the others are served. Nothing issues
  one yet; this is the base for certificates that the portal gets by itself.

### Fixed

- **A load balancer of a suspended project is not started and gets no change, whichever way it is reached**
  (`internal/platform/project/cloud_lb_pve.go`). Each caller had to ask for the project's state itself; now the apply
  does, and also the one of a cluster's load balancer after a build during which the project was suspended. It asks again
  before each start and each push, and a suspension waits for a change that is at work before it pauses the VMs, so a VM
  that was just being started does not stay on.
- **A certificate could be deleted at the moment a listener was given it.** The load balancer then kept its old
  configuration and said that a certificate was missing. The save and the delete now wait for each other.
