package csigw

// token.go makes the gateway's Proxmox token of a compute provider and keeps its rows: the portal token may do both
// with what the managed-services script gives it (docs/proxmox-permissions.md, "The CSI gateway token").

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// Tokens is the gateway as the portal sets it up. The zero Endpoint is a portal without the listener.
type Tokens struct {
	Reg      *Store
	Endpoint Endpoint
	// Provider reads a compute provider, decrypted; Save writes the token pair, and nothing else, on its row.
	Provider func(ctx context.Context, serviceID string) (*externalservice.ExternalService, error)
	Save     func(ctx context.Context, serviceID, tokenID, secret string) error
	// Started is when this API started (State, silent controllers).
	Started time.Time
}

// tokenWait bounds one pass over the token: it holds the token's lock while it calls Proxmox.
const tokenWait = 60 * time.Second

// locked runs fn holding the provider's token lock, with the provider read inside it: a cluster's credential and a
// rotation of the token never pass each other. There is no transaction around it: every pass writes one row, last.
// ponytail: holders and waiters share the 8 connections of the lock pool with the portal's other long locks; a queue
// per provider when many clusters are made at once on one that answers slowly.
func (t *Tokens) locked(ctx context.Context, serviceID string, fn func(ctx context.Context, es *externalservice.ExternalService) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenWait)
	defer cancel()
	_, err := t.Reg.vols.DB().WithAdvisoryLock(ctx, "csi-gateway-token:"+serviceID, false, func() error {
		es, err := t.Provider(ctx, serviceID)
		if err != nil {
			return err
		}
		return fn(ctx, es)
	})
	return err
}

// scope is where the gateway's token needs its rows: the pools and stores of the clusters that hold a credential, the
// stores of the profiles a new cluster is offered, and every store that still holds a cluster's disk.
func (t *Tokens) scope(ctx context.Context, es *externalservice.ExternalService, creds []Credential) (pools, stores []string, err error) {
	if stores, err = t.Reg.liveStorages(ctx, es.ID); err != nil {
		return nil, nil, err
	}
	for _, c := range creds {
		pools, stores = append(pools, c.Pool), append(stores, c.Storages...)
	}
	for _, p := range es.PVEBlockProfiles() {
		for _, s := range p.Storages {
			stores = append(stores, s)
		}
	}
	return tidy(pools), tidy(stores), nil
}

func tidy(in []string) []string {
	slices.Sort(in)
	return slices.DeleteFunc(slices.Compact(in), func(s string) bool { return s == "" })
}

// clients are the portal's client and the gateway's on one provider.
func clients(es *externalservice.ExternalService, gw pve.Config) (portal, gateway *pve.Client, err error) {
	if portal, err = pve.New(es.PVEConfig()); err != nil {
		return nil, nil, err
	}
	gateway, err = pve.New(gw)
	return portal, gateway, err
}

// Grant gives the provider's gateway token its rows on a pool and stores. A provider without a token is
// ErrNoGatewayToken.
func (t *Tokens) Grant(ctx context.Context, serviceID, pool string, storages []string) error {
	return t.locked(ctx, serviceID, func(ctx context.Context, es *externalservice.ExternalService) error {
		return grant(ctx, es, []string{pool}, storages)
	})
}

func grant(ctx context.Context, es *externalservice.ExternalService, pools, stores []string) error {
	cfg, ok := es.PVECSIGatewayConfig()
	if !ok {
		return ErrNoGatewayToken
	}
	portal, gw, err := clients(es, cfg)
	if err != nil {
		return err
	}
	return portal.GrantCSIGateway(ctx, gw, cfg.TokenID, tidy(slices.Clone(pools)), tidy(slices.Clone(stores)))
}

// ControllerSecret gives the gateway's token its rows for the cluster and then mints the cluster's credential
// (Store.ControllerSecret). Every way a cluster gets one comes here: under the token's lock, a rotation either sees the
// credential or gives this one its token.
func (t *Tokens) ControllerSecret(ctx context.Context, c Credential) (secret map[string]string, err error) {
	err = t.locked(ctx, c.ComputeServiceID, func(ctx context.Context, es *externalservice.ExternalService) error {
		if err := grant(ctx, es, []string{c.Pool}, c.Storages); err != nil {
			return err
		}
		var err error
		secret, err = t.Reg.ControllerSecret(ctx, c, t.Endpoint)
		return err
	})
	return secret, err
}

// ErrEndpoint is Ensure on a portal whose listener is off or whose certificate does not fit; the text is State's.
type ErrEndpoint struct{ State State }

func (e *ErrEndpoint) Error() string { return e.State.Message }

// Ensure makes the provider's gateway token work: a new one when there is none, when Proxmox does not accept the one
// there is, or with rotate, and the rows that are missing in any case. The new pair is saved only once it holds every
// right, so a failure before the save leaves the provider as it was and no token behind; after a save whose outcome is
// not known both tokens stay. The token it replaced is deleted when the portal made it; left names one that the portal
// did not make and that still exists, as far as Proxmox tells the portal.
func (t *Tokens) Ensure(ctx context.Context, serviceID string, rotate bool) (left string, err error) {
	var portal *pve.Client
	var old, minted string
	unsure := false // the save failed and may have been taken all the same
	err = t.locked(ctx, serviceID, func(ctx context.Context, es *externalservice.ExternalService) error {
		if s := t.Endpoint.Off("", false, es); s.Code == CodeGatewayOff || s.Code == CodeGatewayCertificate {
			return &ErrEndpoint{s}
		}
		var err error
		if portal, err = pve.New(es.PVEConfig()); err != nil {
			return err
		}
		cfg, works := es.PVECSIGatewayConfig()
		if works && !rotate {
			gw, err := pve.New(cfg)
			if err != nil {
				return err
			}
			if _, err := gw.Permissions(ctx, "/"); pve.IsUnauthorized(err) {
				works = false
			} else if err != nil {
				return err
			}
		}
		if !works || rotate {
			old = cfg.TokenID
			if cfg.TokenID, cfg.Secret, err = portal.MintCSIGatewayToken(ctx); err != nil {
				return err
			}
			minted = cfg.TokenID
		}
		creds, err := t.Reg.liveCredentials(ctx, serviceID)
		if err != nil {
			return err
		}
		pools, stores, err := t.scope(ctx, es, creds)
		if err != nil {
			return err
		}
		gw, err := pve.New(cfg)
		if err != nil {
			return err
		}
		if err := portal.GrantCSIGateway(ctx, gw, cfg.TokenID, pools, stores); err != nil {
			return err
		}
		if minted == "" {
			return nil
		}
		err = t.Save(ctx, serviceID, cfg.TokenID, cfg.Secret)
		if err == nil || errors.Is(err, externalservice.ErrNotFound) {
			return err
		}
		// The write may be in and only its answer lost, and the pass's time may be spent.
		again, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if now, rerr := t.Provider(again, serviceID); rerr == nil {
			if saved, _ := now.PVECSIGatewayConfig(); saved.TokenID == minted {
				return nil
			}
		}
		unsure = true
		return fmt.Errorf("save the new gateway token %s: %w", minted, err)
	})
	if minted == "" {
		return "", err
	}
	// The pass's own time may be spent: what is left to clean up gets its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if unsure {
		// Neither token is deleted, also when the row still names the old one: the write may yet be waiting for the row.
		// A token nobody holds the secret of does no harm.
		slog.Warn("csi gateway: the new token may not be saved; it stays on Proxmox", "service", serviceID, "token", minted, "err", err)
		return "", err
	}
	if err != nil {
		if _, derr := portal.DeleteCSIGatewayToken(ctx, minted); derr != nil {
			slog.Warn("csi gateway: a token that was not put to use could not be deleted", "service", serviceID, "token", minted, "err", derr)
		}
		return "", err
	}
	if old == "" {
		return "", nil
	}
	deleted, derr := portal.DeleteCSIGatewayToken(ctx, old)
	if derr != nil {
		slog.Warn("csi gateway: the token that was replaced could not be deleted", "service", serviceID, "token", old, "err", derr)
		return old, nil
	}
	if deleted {
		return "", nil
	}
	// The reason it was replaced may be that somebody deleted it. A user whose tokens the portal may not list is no proof.
	user, name, _ := strings.Cut(old, "!")
	if have, lerr := portal.ListUserTokens(ctx, user); lerr == nil && !slices.ContainsFunc(have, func(u pve.UserToken) bool { return u.TokenID == name }) {
		return "", nil
	}
	return old, nil
}

// Refused reports an error of the token's pass that no retry changes: Proxmox refused a call, or the rows it took do
// not give the token its rights.
func Refused(err error) bool {
	var ae *pve.APIError
	return errors.Is(err, pve.ErrGatewayRights) || errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403)
}
