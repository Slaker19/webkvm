package libvirt

import (
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"webkvm/internal/models"
)

var chapChange sync.Mutex

// Preserve the pool UUID, initiator and libvirt-specific options. Only replace
// the source auth element, or insert one for a previously anonymous pool.
func replaceCHAP(desc, user, uuid string) (string, error) {
	auth := fmt.Sprintf("<auth type='chap' username='%s'><secret uuid='%s'/></auth>", xmlEscape(user), xmlEscape(uuid))
	dec := xml.NewDecoder(strings.NewReader(desc))
	depth := 0
	source := false
	for {
		pos := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("read iSCSI source: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 1 && t.Name.Local == "source" {
				source = true
			}
			if source && depth == 2 && t.Name.Local == "auth" {
				if err := dec.Skip(); err != nil {
					return "", err
				}
				return desc[:pos] + auth + desc[dec.InputOffset():], nil
			}
			depth++
		case xml.EndElement:
			depth--
			if source && depth == 1 {
				return desc[:pos] + auth + desc[pos:], nil
			}
		}
	}
}

func (c *Connector) rotateCHAP(name, user, pass string) (models.StoragePool, error) {
	chapChange.Lock()
	defer chapChange.Unlock()
	var empty models.StoragePool
	conn := c.storage()
	if conn == nil || c.cfg == nil {
		return empty, errNoConnection
	}
	pool, err := conn.LookupStoragePoolByName(name)
	if err != nil {
		return empty, err
	}
	defer pool.Free()
	active, err := pool.IsActive()
	if err != nil {
		return empty, err
	}
	if active {
		return empty, errors.New("stop the pool before changing CHAP credentials")
	}
	desc, err := pool.GetXMLDesc(0)
	if err != nil {
		return empty, err
	}
	if extractPoolType(desc) != "iscsi" {
		return empty, errors.New("pool type changed")
	}
	old, err := readCHAPSecretRef(c.cfg.DataDir, name)
	if err != nil {
		return empty, err
	}
	// A usage target is unique in libvirt. The pool refers to the new secret
	// by UUID, so it can coexist with the old one until the change commits.
	secret, err := conn.SecretDefineXML(buildCHAPSecretXML(name, "", user), 0)
	if err != nil {
		return empty, err
	}
	defer secret.Free()
	keep := false
	defer func() {
		if !keep {
			_ = secret.Undefine()
		}
	}()
	if err := secret.SetValue([]byte(pass), 0); err != nil {
		return empty, err
	}
	uuid, err := secret.GetUUIDString()
	if err != nil {
		return empty, err
	}
	updated, err := replaceCHAP(desc, user, uuid)
	if err != nil {
		return empty, err
	}
	defer c.poolsChanged()
	ref := SecretRef{PoolName: name, SecretUUID: uuid, CreatedAt: time.Now().Unix()}
	keep, err = commitCHAP(desc, updated, func(desc string) error {
		defined, err := conn.StoragePoolDefineXML(desc, 0)
		if err == nil {
			defined.Free()
		}
		return err
	}, func() error { return persistCHAPSecretRef(c.cfg.DataDir, &ref) })
	if err != nil {
		return empty, err
	}
	chapSecretsMu.Lock()
	chapSecrets[name] = ref
	chapSecretsMu.Unlock()
	if old != nil && old.SecretUUID != "" && old.SecretUUID != uuid && ownsCHAP(desc, old.SecretUUID) {
		if previous, err := conn.LookupSecretByUUIDString(old.SecretUUID); err == nil {
			if err := previous.Undefine(); err != nil {
				slog.Warn("chap_cleanup_failed", "pool", name, "err", err)
			}
			previous.Free()
		}
	}
	return c.storagePoolToModelByName(name)
}

// commitCHAP reports whether the new secret is still referenced. A failed
// rollback must retain both secrets until the pool can be inspected.
func commitCHAP(before, after string, define func(string) error, save func() error) (bool, error) {
	if err := define(after); err != nil {
		return false, err
	}
	if err := save(); err != nil {
		if restoreErr := define(before); restoreErr != nil {
			return true, fmt.Errorf("save CHAP reference: %w, restore pool: %v", err, restoreErr)
		}
		return false, err
	}
	return true, nil
}

func ownsCHAP(desc, uuid string) bool {
	var pool struct {
		Secret struct {
			UUID string `xml:"uuid,attr"`
		} `xml:"source>auth>secret"`
	}
	return xml.Unmarshal([]byte(desc), &pool) == nil && pool.Secret.UUID == uuid
}
