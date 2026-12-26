package libvirt

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"webkvm/internal/models"
)

// nameRE is the libvirt pool name constraint: alphanumeric, dash,
// underscore, dot, plus. We use a stricter subset to keep it safe
// in shell/CLI contexts.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// pathRE is intentionally permissive — paths can contain spaces, but
// we forbid control characters and shell metachars that would let
// the caller escape the XML attribute. We rely on xmlEscape for
// the actual attribute-level escaping.
var pathRE = regexp.MustCompile(`^/[\x20-\x7e]*$`)

// buildPoolXML constructs the libvirt <pool> XML for the supported
// types. Currently: dir, netfs (NFS, CIFS).
//
// The XML is hand-rolled (rather than built with encoding/xml) so
// the output matches what the libvirt CLI tools would produce.
func buildPoolXML(poolType string, req models.CreatePoolRequest) (string, error) {
	if !nameRE.MatchString(req.Name) {
		return "", fmt.Errorf("invalid pool name %q (allowed: A-Z a-z 0-9 . _ -)", req.Name)
	}
	if !pathRE.MatchString(req.Path) {
		return "", fmt.Errorf("invalid target path %q (must be absolute)", req.Path)
	}

	switch poolType {
	case "dir":
		return fmt.Sprintf(`<pool type='dir'>
  <name>%s</name>
  <target>
    <path>%s</path>
  </target>
</pool>`, xmlEscape(req.Name), xmlEscape(req.Path)), nil

	case "netfs":
		// netfs handles both NFS and CIFS — the only difference is
		// the filesystem driver libvirt hands to mount(8) and the
		// optional source format hint.
		if req.SourceHost == "" {
			return "", fmt.Errorf("netfs pool requires source_host")
		}
		if req.SourceDir == "" {
			return "", fmt.Errorf("netfs pool requires source_dir")
		}
		format := req.SourceFormat
		if format == "" {
			format = "nfs"
		}
		if format != "nfs" && format != "cifs" {
			return "", fmt.Errorf("netfs format must be 'nfs' or 'cifs'")
		}

		// CIFS auth block: only emitted when the caller has both
		// populated SourceUsername and resolved a libvirt secret
		// (SecretUUID is set by storage.go after defineCIFSSecret).
		// The API handler rejects requests with only one of the two
		// fields, so seeing SourceUsername set implies the caller
		// meant to authenticate; the SecretUUID guard prevents an
		// unauthenticated pool from accidentally being defined
		// without an <auth> block.
		authBlock := ""
		if format == "cifs" && req.SourceUsername != "" {
			if req.SecretUUID == "" {
				return "", fmt.Errorf("cifs auth requires a libvirt secret (SecretUUID)")
			}
			authBlock = fmt.Sprintf(`  <auth type='cifs' username='%s'>
    <secret uuid='%s'/>
  </auth>
`, xmlEscape(req.SourceUsername), xmlEscape(req.SecretUUID))
		}

		poolXML := fmt.Sprintf(`<pool type='netfs'>
  <name>%s</name>
  <source>
    <host name='%s'/>
    <dir path='%s'/>
    <format type='%s'/>
  </source>
%s  <target>
    <path>%s</path>
  </target>
</pool>`,
			xmlEscape(req.Name),
			xmlEscape(req.SourceHost),
			xmlEscape(req.SourceDir),
			xmlEscape(format),
			authBlock,
			xmlEscape(req.Path),
		)
		return withMountOptions(poolXML), nil

	case "iscsi":
		if req.SourceHost == "" {
			return "", fmt.Errorf("iscsi pool requires source_host")
		}
		targetIQN := req.SourceDevice
		if targetIQN == "" {
			targetIQN = req.SourceIQN
		}
		if targetIQN == "" {
			return "", fmt.Errorf("iscsi pool requires source_device (target IQN)")
		}

		portAttr := ""
		if req.SourcePort > 0 && req.SourcePort != 3260 {
			portAttr = fmt.Sprintf(" port='%d'", req.SourcePort)
		}

		authBlock := ""
		if req.SourceUsername != "" {
			if req.SecretUUID == "" {
				return "", fmt.Errorf("iscsi chap auth requires a libvirt secret (SecretUUID)")
			}
			authBlock = fmt.Sprintf(`    <auth type='chap' username='%s'>
      <secret uuid='%s'/>
    </auth>
`, xmlEscape(req.SourceUsername), xmlEscape(req.SecretUUID))
		}

		return fmt.Sprintf(`<pool type='iscsi'>
  <name>%s</name>
  <source>
    <host name='%s'%s/>
    <device path='%s'/>
%s  </source>
  <target>
    <path>%s</path>
  </target>
</pool>`,
			xmlEscape(req.Name),
			xmlEscape(req.SourceHost),
			portAttr,
			xmlEscape(targetIQN),
			authBlock,
			xmlEscape(req.Path),
		), nil

	default:
		return "", fmt.Errorf("unsupported pool type %q (use 'dir', 'netfs' or 'iscsi')", poolType)
	}
}

// xmlEscape escapes the four XML attribute special characters.
func xmlEscape(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '<':
			out = append(out, '&', 'l', 't', ';')
		case '>':
			out = append(out, '&', 'g', 't', ';')
		case '&':
			out = append(out, '&', 'a', 'm', 'p', ';')
		case '\'':
			out = append(out, '&', 'a', 'p', 'o', 's', ';')
		case '"':
			out = append(out, '&', 'q', 'u', 'o', 't', ';')
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

// diskDriverXMLAttrs builds the attribute list for a disk's <driver>
// element, applying the recommended cache='none' io='native' profile
// and/or discard='unmap' (TRIM passthrough) when requested.
func diskDriverXMLAttrs(format string, cacheIO, discard *bool) string {
	attrs := fmt.Sprintf("name='qemu' type='%s'", xmlEscape(format))
	if cacheIO != nil && *cacheIO {
		attrs += " cache='none' io='native'"
	}
	if discard != nil && *discard {
		attrs += " discard='unmap'"
	}
	return attrs
}

// extractPoolFormatFromXML pulls the <format type='...'> value out
// of a libvirt pool <source> block. Returns "" if absent.
func extractPoolFormatFromXML(xml string) string {
	const marker = "<format type='"
	i := strings.Index(xml, marker)
	if i < 0 {
		const marker2 = `<format type="`
		i = strings.Index(xml, marker2)
		if i < 0 {
			return ""
		}
		i += len(marker2)
	} else {
		i += len(marker)
	}
	j := strings.IndexAny(xml[i:], "'\"")
	if j < 0 {
		return ""
	}
	return xml[i : i+j]
}

// extractSourceHost returns the host name from <source><host name='...'/>
// in the pool XML. Returns "" if absent.
func extractSourceHost(xml string) string {
	const marker = "<host name='"
	i := strings.Index(xml, marker)
	if i < 0 {
		const m2 = `<host name="`
		i = strings.Index(xml, m2)
		if i < 0 {
			return ""
		}
		i += len(m2)
	} else {
		i += len(marker)
	}
	j := strings.IndexAny(xml[i:], "'\"")
	if j < 0 {
		return ""
	}
	return xml[i : i+j]
}

// extractSourceDir returns the dir path from <source><dir path='...'/>
// in the pool XML. Returns "" if absent.
func extractSourceDir(xml string) string {
	const marker = "<dir path='"
	i := strings.Index(xml, marker)
	if i < 0 {
		const m2 = `<dir path="`
		i = strings.Index(xml, m2)
		if i < 0 {
			return ""
		}
		i += len(m2)
	} else {
		i += len(marker)
	}
	j := strings.IndexAny(xml[i:], "'\"")
	if j < 0 {
		return ""
	}
	return xml[i : i+j]
}

// extractSourcePort returns the port from <source><host ... port='...'/> in the pool XML. Returns 0 if absent.
func extractSourcePort(xml string) int {
	const marker = " port='"
	i := strings.Index(xml, marker)
	if i < 0 {
		const m2 = ` port="`
		i = strings.Index(xml, m2)
		if i < 0 {
			return 0
		}
		i += len(m2)
	} else {
		i += len(marker)
	}
	j := strings.IndexAny(xml[i:], "'\"")
	if j < 0 {
		return 0
	}
	p, _ := strconv.Atoi(xml[i : i+j])
	return p
}

// extractSourceDevice returns the device path (target IQN) from <source><device path='...'/> in the pool XML. Returns "" if absent.
func extractSourceDevice(xml string) string {
	const marker = "<device path='"
	i := strings.Index(xml, marker)
	if i < 0 {
		const m2 = `<device path="`
		i = strings.Index(xml, m2)
		if i < 0 {
			return ""
		}
		i += len(m2)
	} else {
		i += len(marker)
	}
	j := strings.IndexAny(xml[i:], "'\"")
	if j < 0 {
		return ""
	}
	return xml[i : i+j]
}

// withMountOptions adds to a pool the options its share needs. A pool that
// already has some keeps them.
//
//   - NFS is only tried once. If the server is off, mount tries for two minutes,
//     and when the host starts libvirt answers nobody until that ends.
//   - By default only root can write to an SMB share, and QEMU does not run as
//     root: no VM on it started.
func withMountOptions(poolXML string) string {
	var options []string
	switch extractPoolFormatFromXML(poolXML) {
	case "nfs", "auto":
		options = []string{"retry=0"}
	case "cifs":
		options = []string{"file_mode=0777", "dir_mode=0777"}
	default:
		return poolXML
	}
	const root = "<pool type='netfs'>"
	end := strings.LastIndex(poolXML, "</pool>")
	if end < 0 || !strings.Contains(poolXML, root) || strings.Contains(poolXML, ":mount_opts>") {
		return poolXML
	}
	poolXML = poolXML[:end] + "  <fs:mount_opts>\n"
	for _, option := range options {
		poolXML += "    <fs:option name='" + option + "'/>\n"
	}
	poolXML += "  </fs:mount_opts>\n</pool>"
	return strings.Replace(poolXML, root, "<pool type='netfs' xmlns:fs='http://libvirt.org/schemas/storagepool/fs/1.0'>", 1)
}
