package libvirt

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"time"

	"webkvm/internal/models"

	"libvirt.org/go/libvirt"
)

// webkvm metadata XML namespace & root. Stored inside the libvirt
// domain's <metadata> element. We use the *raw* XML form (not
// namespace-qualified Go types) so the structure is easy to inspect
// with `virsh dumpxml`.
//
// The namespace URL is kept stable across renames so VMs that were
// created under the legacy `webvm` namespace continue to parse.
// Changing the URL would orphan metadata on every existing VM.
const (
	webkvmNamespace = "https://webvm.local/ns"
	webkvmPrefix    = "webkvm"
)

func nowUnix() int64 { return time.Now().Unix() }

// xmlMetaRoot is the wrapper element we write into <metadata>. Note that
// libvirt expects a single root child; we keep <meta> as the WebKVM root
// and any future per-feature elements go inside it.
type xmlMetaRoot struct {
	XMLName   xml.Name `xml:"meta"`
	XMLNS     string   `xml:"xmlns,attr"`
	Alias     string   `xml:"alias,omitempty"`
	Notes     string   `xml:"notes,omitempty"`
	Cover     string   `xml:"cover,omitempty"`
	Groups    []string `xml:"groups>group,omitempty"`
	Tags      []string `xml:"tags>tag,omitempty"`
	Owner     string   `xml:"owner,omitempty"`
	Template  bool     `xml:"template,omitempty"`
	Shared    bool     `xml:"shared,omitempty"`
	Protected bool     `xml:"protected,omitempty"`
	ExpiresAt int64    `xml:"expires_at,omitempty"`
	CiUser    string   `xml:"ci_user,omitempty"`
	AppInfo   string   `xml:"app_info,omitempty"`
	UpdatedAt int64    `xml:"updated_at,omitempty"`
}

// CanonicalDomainID resolves a UUID or name to the libvirt domain UUID.
func (c *Connector) CanonicalDomainID(id string) (string, error) {
	dom, err := c.lookupDomain(id)
	if err != nil {
		return "", err
	}
	defer dom.Free()
	return dom.GetUUIDString()
}

// GetVMMeta fetches and parses the <metadata><webkvm:meta> element of a
// domain. Returns an empty VMMeta (not an error) if the domain has no
// WebKVM metadata yet.
func (c *Connector) GetVMMeta(uuid string) (models.VMMeta, error) {
	dom, err := c.lookupDomain(uuid)
	if err != nil {
		return models.VMMeta{}, err
	}
	defer dom.Free()

	return getDomainVMMeta(dom)
}

func getDomainVMMeta(dom *libvirt.Domain) (models.VMMeta, error) {
	raw, err := dom.GetMetadata(libvirt.DOMAIN_METADATA_ELEMENT, webkvmNamespace, libvirt.DOMAIN_AFFECT_CONFIG)
	if err != nil {
		if errors.Is(err, libvirt.ERR_NO_DOMAIN_METADATA) {
			return models.VMMeta{}, nil
		}
		return models.VMMeta{}, err
	}
	if raw == "" {
		return models.VMMeta{}, nil
	}

	var root xmlMetaRoot
	dec := xml.NewDecoder(bytes.NewReader([]byte(raw)))
	if err := dec.Decode(&root); err != nil {
		return models.VMMeta{}, fmt.Errorf("parse webkvm metadata: %w", err)
	}
	return models.VMMeta{
		Alias:     root.Alias,
		Notes:     root.Notes,
		Cover:     root.Cover,
		Groups:    root.Groups,
		Tags:      root.Tags,
		OwnerID:   root.Owner,
		Template:  root.Template,
		Shared:    root.Shared,
		Protected: root.Protected,
		ExpiresAt: root.ExpiresAt,
		CiUser:    root.CiUser,
		AppInfo:   root.AppInfo,
		UpdatedAt: root.UpdatedAt,
	}, nil
}

// SetVMMeta writes the VMMeta to the domain's <metadata> element,
// replacing any previous WebKVM metadata (read-modify-write keeps
// non-WebKVM metadata intact via libvirt's namespace handling).
func (c *Connector) SetVMMeta(uuid string, meta models.VMMeta) error {
	dom, err := c.lookupDomain(uuid)
	if err != nil {
		return err
	}
	defer dom.Free()

	body, err := vmMetaXML(meta)
	if err != nil {
		return err
	}
	xmlStr := xml.Header + body
	// SetMetadata expects a namespace URI as key and the XML as the value.
	return dom.SetMetadata(libvirt.DOMAIN_METADATA_ELEMENT, xmlStr, webkvmPrefix, webkvmNamespace, libvirt.DOMAIN_AFFECT_CONFIG)
}

// vmMetaXML encodes the WebKVM element of a <metadata>.
func vmMetaXML(meta models.VMMeta) (string, error) {
	root := xmlMetaRoot{
		XMLNS:     webkvmNamespace,
		Alias:     meta.Alias,
		Notes:     meta.Notes,
		Cover:     meta.Cover,
		Groups:    meta.Groups,
		Tags:      meta.Tags,
		Owner:     meta.OwnerID,
		Template:  meta.Template,
		Shared:    meta.Shared,
		Protected: meta.Protected,
		ExpiresAt: meta.ExpiresAt,
		CiUser:    meta.CiUser,
		AppInfo:   meta.AppInfo,
		UpdatedAt: meta.UpdatedAt,
	}
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(root); err != nil {
		return "", fmt.Errorf("encode webkvm metadata: %w", err)
	}

	return buf.String(), nil
}

// UpdateVMMeta reads the current metadata, applies the given partial
// update, and writes it back. nil pointers in the update mean "leave
// unchanged"; nil groups means "clear the list".
func (c *Connector) UpdateVMMeta(uuid string, upd models.VMMetaUpdate) (models.VMMeta, error) {
	current, err := c.GetVMMeta(uuid)
	if err != nil {
		return models.VMMeta{}, err
	}
	if upd.Alias != nil {
		current.Alias = *upd.Alias
	}
	if upd.Notes != nil {
		current.Notes = *upd.Notes
	}
	if upd.Cover != nil {
		current.Cover = *upd.Cover
	}
	if upd.Groups != nil {
		if *upd.Groups == nil {
			current.Groups = nil
		} else {
			current.Groups = *upd.Groups
		}
	}
	if upd.Tags != nil {
		if *upd.Tags == nil {
			current.Tags = nil
		} else {
			current.Tags = *upd.Tags
		}
	}
	if upd.OwnerID != nil {
		current.OwnerID = *upd.OwnerID
	}
	if upd.Template != nil {
		current.Template = *upd.Template
	}
	if upd.Shared != nil {
		current.Shared = *upd.Shared
	}
	if upd.Protected != nil {
		current.Protected = *upd.Protected
	}
	if upd.ExpiresAt != nil {
		current.ExpiresAt = *upd.ExpiresAt
	}
	if upd.CiUser != nil {
		current.CiUser = *upd.CiUser
	}
	if upd.AppInfo != nil {
		current.AppInfo = *upd.AppInfo
	}
	current.UpdatedAt = nowUnix()
	if err := c.SetVMMeta(uuid, current); err != nil {
		return models.VMMeta{}, err
	}
	return current, nil
}
