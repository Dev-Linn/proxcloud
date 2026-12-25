package acme

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	proto "github.com/mholt/acmez/v3/acme"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// accountRow is a row of acmeAccount: one account per owner and authority. An authority may skip the challenge for a name
// the same account proved lately, so with an account for the whole site one project could get a certificate for a name
// another one proved.
type accountRow struct {
	ID        string    `json:"id"`
	Owner     string    `json:"projectId"`
	Authority string    `json:"authority"`
	Directory string    `json:"directory,omitempty"`
	URL       string    `json:"url,omitempty"` // "" until the authority knows the account
	KeyID     string    `json:"keyId"`         // the portal key the account key is sealed with (public)
	Sealed    string    `json:"sealed"`        // base64 of the sealed account key
	CreatedAt time.Time `json:"createdAt"`
}

func accountID(owner, authority string) string { return owner + "/" + authority }

func (r *accountRow) aad() []byte { return []byte("acme-account\x00" + r.Owner + "\x00" + r.Authority) }

// account is the owner's account at the authority, registered on first use. The key is stored before the authority hears
// of it, and registering a key twice gives the same account: a stop in between makes no second one, of which the authority
// allows few.
func (e *Engine) account(ctx context.Context, owner string, auth *Authority, client *proto.Client) (proto.Account, error) {
	row := accountRow{ID: accountID(owner, auth.ID), Owner: owner, Authority: auth.ID}
	var key crypto.Signer
	rows := e.DB.C(accountTable)
	err := e.DB.WithTx(ctx, func(tc context.Context) error {
		if err := e.DB.LockXact(tc, "acme-account:"+row.ID); err != nil {
			return err
		}
		found, err := rows.Get(tc, row.ID, &row)
		if err != nil {
			return err
		}
		if found {
			blob, err := base64.StdEncoding.DecodeString(row.Sealed)
			if err != nil {
				return textcrypt.ErrBlob
			}
			der, err := e.Keys.Open(row.KeyID, blob, row.aad())
			if err != nil {
				return err
			}
			key, err = x509.ParseECPrivateKey(der)
			return err
		}
		made, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		key = made
		der, err := x509.MarshalECPrivateKey(made)
		if err != nil {
			return err
		}
		id, blob, err := e.Keys.Seal(der, row.aad())
		if err != nil {
			return err
		}
		if row.CreatedAt, err = e.clock(tc); err != nil {
			return err
		}
		row.KeyID, row.Sealed = id, base64.StdEncoding.EncodeToString(blob)
		_, err = rows.InsertOne(tc, &row)
		return err
	})
	if err != nil {
		return proto.Account{}, err
	}
	if row.URL != "" && row.Directory == auth.Directory {
		return proto.Account{Status: proto.StatusValid, Location: row.URL, PrivateKey: key}, nil
	}
	acct, err := client.NewAccount(ctx, proto.Account{TermsOfServiceAgreed: true, PrivateKey: key})
	if err != nil {
		return acct, err
	}
	if acct.Status != proto.StatusValid || acct.Location == "" {
		return acct, fmt.Errorf("the new account is %q", acct.Status)
	}
	_, err = rows.SetByID(ctx, row.ID, pgdoc.M{"url": acct.Location, "directory": auth.Directory}, nil)
	return acct, err
}

// forgetAccount makes the next try register the account again: the authority said that it does not know it.
func (e *Engine) forgetAccount(ctx context.Context, owner, authority string) error {
	_, err := e.DB.C(accountTable).SetByID(ctx, accountID(owner, authority), nil, []string{"url"})
	return err
}

// newKey makes the private key of a certificate.
func newKey(keyType string) (key crypto.Signer, keyPEM string, err error) {
	switch keyType {
	case KeyECDSA:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case KeyRSA:
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		err = errors.New("unknown kind of key")
	}
	if err != nil {
		return nil, "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, "", err
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}
