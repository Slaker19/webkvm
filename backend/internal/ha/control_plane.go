package ha

import (
	"context"
	"encoding/xml"
	"fmt"
	"strings"
	"webkvm/internal/sysutil"
)

// Control-plane check codes.
const (
	CPGroupMissing      = "cp_group_missing"
	CPFsNotDataDir      = "cp_fs_not_data_dir"
	CPNoVIP             = "cp_no_vip"
	CPAppAgentMissing   = "cp_app_agent_missing"
	CPColocationMissing = "cp_colocation_missing"
	CPOrderMissing      = "cp_order_missing"
)

// Check is one failed control-plane verification.
type Check struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
}

// VerifyControlPlane inspects the CIB for an existing control plane group and
// returns only the failing checks (empty = healthy, adopt it as is). dataDir
// is optional: when given, the Filesystem must mount exactly there.
func VerifyControlPlane(cib []byte, cpGroup string, dataDir ...string) []Check {
	cpGroup = normCPGroup(cpGroup)
	var root xmlElement
	if err := xml.Unmarshal(cib, &root); err != nil {
		return []Check{{Code: CPGroupMissing, Detail: "the CIB is not readable", Fix: "Check `pcs cluster cib`."}}
	}
	prims := cibPrimitives(root)
	members := []cibPrimitive{}
	for _, p := range prims {
		if p.Group == cpGroup {
			members = append(members, p)
		}
	}
	if len(members) == 0 {
		return []Check{{Code: CPGroupMissing, Detail: "group " + cpGroup + " does not exist or is empty",
			Fix: "Create it with the steps in section 8.6 of docs/runbooks/HA-CLUSTER.md, or set ha.cp_group to the existing group."}}
	}
	out := []Check{}
	var hasFS, fsOK, hasVIP, hasApp bool
	for _, p := range members {
		switch {
		case p.Agent == "ocf:heartbeat:Filesystem":
			hasFS = true
			if len(dataDir) == 0 || dataDir[0] == "" || strings.TrimRight(p.Params["directory"], "/") == strings.TrimRight(dataDir[0], "/") {
				fsOK = true
			}
		case p.Agent == "ocf:heartbeat:IPaddr2":
			hasVIP = true
		case p.Agent == "ocf:webkvm:webkvm":
			hasApp = true
		}
	}
	if !hasFS || !fsOK {
		out = append(out, Check{Code: CPFsNotDataDir, Detail: "no Filesystem in " + cpGroup + " mounts DATA_DIR",
			Fix: "Add an ocf:heartbeat:Filesystem on the DRBD device with directory=<DATA_DIR>."})
	}
	if !hasVIP {
		out = append(out, Check{Code: CPNoVIP, Detail: "no IPaddr2 resource in " + cpGroup,
			Fix: "Add an ocf:heartbeat:IPaddr2 virtual IP to the group."})
	}
	if !hasApp {
		out = append(out, Check{Code: CPAppAgentMissing, Detail: "no ocf:webkvm:webkvm resource in " + cpGroup,
			Fix: "Add it: pcs resource create webkvm-app ocf:webkvm:webkvm --group " + cpGroup + ". Pacemaker starts WebKVM from then on, so the webkvm service stays disabled."})
	}
	clones := map[string]bool{}
	var collect func(e xmlElement)
	collect = func(e xmlElement) {
		for _, c := range e.Children {
			if c.XMLName.Local == "clone" || c.XMLName.Local == "master" {
				clones[c.attr("id")] = true
			}
			collect(c)
		}
	}
	collect(root)
	colocated, ordered := false, false
	if cs := root.find("constraints"); cs != nil {
		for _, c := range cs.Children {
			switch c.XMLName.Local {
			case "rsc_colocation":
				role := c.attr("with-rsc-role")
				if inGroup(c.attr("rsc"), cpGroup, members) && clones[c.attr("with-rsc")] && (role == "Promoted" || role == "Master") {
					colocated = true
				}
			case "rsc_order":
				action := c.attr("first-action")
				if clones[c.attr("first")] && (action == "promote") && inGroup(c.attr("then"), cpGroup, members) {
					ordered = true
				}
			}
		}
	}
	if !colocated {
		out = append(out, Check{Code: CPColocationMissing, Detail: "no colocation of " + cpGroup + " with the Promoted DRBD clone",
			Fix: "pcs constraint colocation add " + cpGroup + " with Promoted <drbd-clone> score=INFINITY"})
	}
	if !ordered {
		out = append(out, Check{Code: CPOrderMissing, Detail: "no promote-then-start order from the DRBD clone to " + cpGroup,
			Fix: "pcs constraint order promote <drbd-clone> then start " + cpGroup})
	}
	return out
}

func inGroup(id, group string, members []cibPrimitive) bool {
	if id == group {
		return true
	}
	for _, m := range members {
		if m.ID == id {
			return true
		}
	}
	return false
}

// ControlPlaneChecks reads the live CIB and verifies the control plane.
func ControlPlaneChecks(ctx context.Context, runner sysutil.CommandRunner, cpGroup string, dataDir ...string) ([]Check, error) {
	if runner == nil {
		return nil, ErrPacemakerUnavailable
	}
	cib, err := runReadOnly(ctx, runner, "cluster", "cib")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPacemakerUnavailable, err)
	}
	return VerifyControlPlane(cib, cpGroup, dataDir...), nil
}
