package ha

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Blocking preflight and execution error codes for node join.
const (
	CodeHostAlreadyInCluster = "host_already_in_cluster"
	CodeDNSIncoherent        = "dns_incoherent"
	CodeTimeSyncInactive     = "time_sync_inactive"
	CodeVersionIncompatible  = "version_incompatible"
	CodeJoinerClustered      = "joiner_already_clustered"
	CodeClusterUnhealthy     = "cluster_unhealthy"
	CodeNetworkUnreachable   = "network_unreachable"
	CodeConfigBackupFailed   = "config_backup_failed"
	CodeNodeAddFailed        = "node_add_failed"
	CodeNodeVerifyFailed     = "node_verify_failed"
)

const (
	defaultCorosyncPort = "5405"
	pcsdPort            = "2224"
	joinVerifyAttempts  = 6
	joinVerifyInterval  = 5 * time.Second
)

// NodeJoinRequest is the input for adding one unclustered host to an existing
// Pacemaker/Corosync cluster.
type NodeJoinRequest struct {
	Host           string `json:"host"`
	Name           string `json:"name,omitempty"`
	Address        string `json:"address,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// JoinerProbeResult describes the remote pre-join state of the candidate node.
type JoinerProbeResult struct {
	PCSVersion       string
	CorosyncVersion  string
	PacemakerVersion string
	HasCorosyncConf  bool
	HasCIB           bool
	ClusterActive    bool
	TimeSynced       *bool
	PartialVersions  bool
}

// NodeJoinStatus captures the step-by-step state and artifacts of a node join job.
type NodeJoinStatus struct {
	Host              string      `json:"host"`
	Address           string      `json:"address,omitempty"`
	State             string      `json:"state"`
	Steps             []SetupStep `json:"steps"`
	FailedStep        string      `json:"failed_step,omitempty"`
	Error             string      `json:"error,omitempty"`
	ErrorCode         string      `json:"error_code,omitempty"`
	BackupPath        string      `json:"backup_path,omitempty"`
	Idempotent        bool        `json:"idempotent,omitempty"`
	Log               []string    `json:"log"`
	CommandsRemaining []string    `json:"commands_remaining"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

// NodeJoinProgressFn receives progress updates during JoinClusterNode.
type NodeJoinProgressFn func(pct float64, stage string, logLine string, status NodeJoinStatus)

// NodeJoinOptions customizes timing/testing hooks for JoinClusterNode.
type NodeJoinOptions struct {
	Now            func() time.Time
	Sleep          func(time.Duration)
	VerifyAttempts int
	VerifyInterval time.Duration
	OnProgress     NodeJoinProgressFn
}

var nodeJoinStepOrder = []string{
	"preflight_host_not_in_cluster",
	"preflight_dns",
	"preflight_time_sync",
	"preflight_versions",
	"preflight_joiner_clean",
	"preflight_cluster_healthy",
	"preflight_reachability",
	"preflight_backup",
	"auth_check",
	"node_add",
	"verify_online",
}

type joinRecord struct {
	Host        string    `json:"host"`
	Address     string    `json:"address,omitempty"`
	ClusterName string    `json:"cluster_name,omitempty"`
	JoinedAt    time.Time `json:"joined_at"`
}

type persistedJoins struct {
	Joins []joinRecord `json:"joins"`
}

func parseValidNodeIP(raw string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return netip.Addr{}, false
	}
	if ip.Is4() {
		b := ip.As4()
		// 0.0.0.0/8 ("this network") and the limited broadcast are not node addresses.
		if b[0] == 0 || b == [4]byte{255, 255, 255, 255} {
			return netip.Addr{}, false
		}
	}
	return ip, true
}

func filterValidNodeIPs(raw []string) []string {
	parsed := make([]string, 0, len(raw))
	for _, r := range raw {
		if ip, ok := parseValidNodeIP(r); ok {
			parsed = append(parsed, ip.String())
		}
	}
	return parsed
}

// NormalizeNodeJoinRequest validates and normalizes a NodeJoinRequest.
func NormalizeNodeJoinRequest(req NodeJoinRequest) (NodeJoinRequest, error) {
	host := strings.TrimSpace(req.Host)
	if host == "" {
		host = strings.TrimSpace(req.Name)
	}
	if !PacemakerNodeRE.MatchString(host) {
		return NodeJoinRequest{}, newCodedError("invalid_node_name", "host must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
	}
	addr := strings.TrimSpace(req.Address)
	if addr != "" {
		ip, ok := parseValidNodeIP(addr)
		if !ok {
			return NodeJoinRequest{}, newCodedError("invalid_node_address", "address must be a valid unicast IP address")
		}
		addr = ip.String()
	}
	return NodeJoinRequest{
		Host:           host,
		Address:        addr,
		IdempotencyKey: strings.TrimSpace(req.IdempotencyKey),
	}, nil
}

// JoinClusterNode runs the full node-join workflow:
// idempotency check -> 8 blocking preflights (incl. CIB + corosync.conf backup)
// -> auth-state check -> `pcs cluster node add <host> --start --enable`
// -> verify Online in `pcs status`.
//
// Any failure before `node_add` executes zero cluster mutations. A mid-way
// failure during `node_add` or `verify_online` stops and deauths only the
// joiner node (`pcs cluster stop <host>`, `pcs host deauth <host>`), leaving
// surviving cluster members and resources untouched.
func JoinClusterNode(ctx context.Context, env ClusterEnv, rawReq NodeJoinRequest, opts ...NodeJoinOptions) (NodeJoinStatus, error) {
	var opt NodeJoinOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Sleep == nil {
		opt.Sleep = time.Sleep
	}
	if opt.VerifyAttempts <= 0 {
		opt.VerifyAttempts = joinVerifyAttempts
	}
	if opt.VerifyInterval == 0 {
		opt.VerifyInterval = joinVerifyInterval
	}

	steps := make([]SetupStep, 0, len(nodeJoinStepOrder))
	for _, id := range nodeJoinStepOrder {
		steps = append(steps, SetupStep{ID: id, State: StepPending})
	}
	status := NodeJoinStatus{
		Host:              strings.TrimSpace(rawReq.Host),
		Address:           strings.TrimSpace(rawReq.Address),
		State:             SetupRunning,
		Steps:             steps,
		Log:               []string{},
		CommandsRemaining: []string{},
		UpdatedAt:         opt.Now().UTC(),
	}

	emit := func(pct float64, stage, line string) {
		if line != "" {
			status.Log = append(status.Log, opt.Now().Format("15:04:05")+" "+line)
			if len(status.Log) > setupLogLimit {
				status.Log = append([]string(nil), status.Log[len(status.Log)-setupLogLimit:]...)
			}
		}
		status.UpdatedAt = opt.Now().UTC()
		if opt.OnProgress != nil {
			opt.OnProgress(pct, stage, line, cloneJoinStatus(status))
		}
	}
	setStep := func(id, state, detail string) {
		for i := range status.Steps {
			if status.Steps[i].ID == id {
				status.Steps[i].State = state
				status.Steps[i].Detail = detail
				break
			}
		}
	}
	failStep := func(step, code, msg string, pct float64, remaining []string) (NodeJoinStatus, error) {
		setStep(step, StepFailed, msg)
		status.State = SetupFailed
		status.FailedStep = step
		status.ErrorCode = code
		status.Error = msg
		if remaining != nil {
			status.CommandsRemaining = remaining
		}
		emit(pct, step, fmt.Sprintf("FAILED %s (%s): %s", step, code, msg))
		return cloneJoinStatus(status), newCodedError(code, msg)
	}

	if pve, err := env.PVEManaged(ctx); err != nil || pve {
		return failStep(nodeJoinStepOrder[0], CodeProxmoxManaged, ProxmoxManagedMessage, 5, nil)
	}
	req, err := NormalizeNodeJoinRequest(rawReq)
	if err != nil {
		return failStep(nodeJoinStepOrder[0], codedErrorCode(err, "invalid_node_name"), err.Error(), 5, nil)
	}
	status.Host = req.Host
	status.Address = req.Address

	// Idempotent retry check: if this host was already joined by WebKVM and is
	// currently Online in the healthy cluster, return success without running
	// `pcs cluster node add` again.
	st := ProbePacemaker(ctx, env.Runner)
	if isIdempotentJoin(env, req, st) {
		for i := range status.Steps {
			status.Steps[i].State = StepSkipped
			status.Steps[i].Detail = "already joined and online"
		}
		status.State = SetupDone
		status.Idempotent = true
		emit(100, "done", fmt.Sprintf("node %s is already joined and online (idempotent no-op)", req.Host))
		return cloneJoinStatus(status), nil
	}

	// Preflight 1: host not already in cluster.
	setStep("preflight_host_not_in_cluster", StepRunning, "")
	emit(10, "preflight_host_not_in_cluster", "checking that "+req.Host+" is not already in the cluster")
	coroNodes, coroPort, coroErr := readCorosyncNodes(env.CorosyncConf)
	if coroErr != nil {
		return failStep("preflight_host_not_in_cluster", CodeClusterUnhealthy, "cannot read corosync.conf: "+coroErr.Error(), 10, nil)
	}
	if reason := findHostInCluster(req, st, coroNodes); reason != "" {
		return failStep("preflight_host_not_in_cluster", CodeHostAlreadyInCluster, reason, 10, nil)
	}
	setStep("preflight_host_not_in_cluster", StepDone, "host not present in cluster")

	// Preflight 2: DNS forward/reverse coherence.
	setStep("preflight_dns", StepRunning, "")
	emit(18, "preflight_dns", "checking forward and reverse DNS coherence for "+req.Host)
	targetIP, dnsErr := checkDNSCoherent(ctx, env, req.Host, req.Address)
	if dnsErr != nil {
		return failStep("preflight_dns", CodeDNSIncoherent, dnsErr.Error(), 18, nil)
	}
	setStep("preflight_dns", StepDone, "resolved "+req.Host+" <-> "+targetIP)

	// Preflight 3: time sync active.
	setStep("preflight_time_sync", StepRunning, "")
	emit(26, "preflight_time_sync", "checking local NTP time synchronization")
	if err := checkLocalTimeSync(ctx, env); err != nil {
		return failStep("preflight_time_sync", CodeTimeSyncInactive, err.Error(), 26, nil)
	}
	setStep("preflight_time_sync", StepDone, "time synchronization active")

	// Preflight 4 & 5: probe joiner once for versions and unclustered state.
	setStep("preflight_versions", StepRunning, "")
	emit(34, "preflight_versions", "checking pcs/corosync/pacemaker version compatibility")
	localVers, err := readLocalClusterVersions(ctx, env)
	if err != nil {
		return failStep("preflight_versions", CodeVersionIncompatible, err.Error(), 34, nil)
	}
	joinerInfo, err := probeJoinerNode(ctx, env, req.Host, targetIP)
	if err != nil {
		code := CodeNetworkUnreachable
		if ce := codedErrorCode(err, ""); ce != "" {
			code = ce
		}
		return failStep("preflight_versions", code, err.Error(), 34, nil)
	}
	if joinerInfo.TimeSynced != nil && !*joinerInfo.TimeSynced {
		return failStep("preflight_time_sync", CodeTimeSyncInactive, "joiner node "+req.Host+" time synchronization is not active", 34, nil)
	}
	if err := checkVersionsCompatible(localVers, joinerInfo); err != nil {
		return failStep("preflight_versions", CodeVersionIncompatible, err.Error(), 34, nil)
	}
	setStep("preflight_versions", StepDone, fmt.Sprintf("pcs %s, corosync %s, pacemaker %s", localVers.PCS, localVers.Corosync, localVers.Pacemaker))

	// Preflight 5: joiner never clustered (no corosync.conf/CIB).
	setStep("preflight_joiner_clean", StepRunning, "")
	emit(42, "preflight_joiner_clean", "verifying joiner "+req.Host+" has never been clustered")
	if joinerInfo.HasCorosyncConf || joinerInfo.HasCIB || joinerInfo.ClusterActive {
		return failStep("preflight_joiner_clean", CodeJoinerClustered, "joiner "+req.Host+" already has cluster configuration or active cluster services", 42, nil)
	}
	setStep("preflight_joiner_clean", StepDone, "no prior cluster configuration on "+req.Host)

	// Preflight 6: cluster healthy (quorum, no in-progress jobs).
	setStep("preflight_cluster_healthy", StepRunning, "")
	emit(50, "preflight_cluster_healthy", "checking cluster quorum and active jobs")
	if err := checkClusterHealthy(env, st); err != nil {
		return failStep("preflight_cluster_healthy", CodeClusterUnhealthy, err.Error(), 50, nil)
	}
	setStep("preflight_cluster_healthy", StepDone, fmt.Sprintf("quorum ok, %d/%d nodes online", st.NodesOnline, st.NodesConfigured))

	// Preflight 7 (reachability): corosync/pcsd reachability.
	setStep("preflight_reachability", StepRunning, "")
	emit(58, "preflight_reachability", "checking pcsd/corosync network reachability to "+targetIP)
	if err := checkJoinReachability(ctx, env, targetIP, coroPort, coroNodes); err != nil {
		return failStep("preflight_reachability", CodeNetworkUnreachable, err.Error(), 58, nil)
	}
	setStep("preflight_reachability", StepDone, "pcsd:"+pcsdPort+" and corosync:"+coroPort+" reachable")

	// Preflight 8: capture config backup (CIB + corosync.conf) before any mutation.
	setStep("preflight_backup", StepRunning, "")
	emit(66, "preflight_backup", "capturing CIB and corosync.conf backup")
	backupPath, err := captureClusterBackupForOp(ctx, env, "node_add", "pre-join", req.Host, st.ClusterName, opt.Now())
	if err != nil {
		return failStep("preflight_backup", CodeConfigBackupFailed, err.Error(), 66, nil)
	}
	status.BackupPath = backupPath
	setStep("preflight_backup", StepDone, backupPath)

	// Auth-state check (pcsd known-hosts must contain the joiner).
	setStep("auth_check", StepRunning, "")
	emit(74, "auth_check", "verifying pcs host auth state for "+req.Host)
	missing, unknown := env.hostAuth(ClusterRequest{Nodes: []ClusterNode{{Name: req.Host, Address: targetIP}}})
	if unknown {
		return failStep("auth_check", CodeHostAuthUnknown, "pcsd known-hosts could not be read: authenticate the host first", 74,
			[]string{fmt.Sprintf("sudo pcs host auth -u hacluster %s", req.Host)})
	}
	if len(missing) > 0 {
		return failStep("auth_check", CodeHostAuthMissing, "pcs host auth has not been performed for "+missing[0], 74,
			[]string{fmt.Sprintf("sudo pcs host auth -u hacluster %s", req.Host)})
	}
	setStep("auth_check", StepDone, req.Host+" authenticated in pcsd known-hosts")

	// Mutation: `pcs cluster node add <host> [addr=<addr>] --start --enable`.
	setStep("node_add", StepRunning, "")
	addArgs := []string{"cluster", "node", "add", req.Host}
	if req.Address != "" {
		addArgs = append(addArgs, "addr="+req.Address)
	}
	addArgs = append(addArgs, "--start", "--enable")
	emit(82, "node_add", "$ pcs "+strings.Join(addArgs, " "))
	if out, addErr := env.run(ctx, 5*time.Minute, "pcs", addArgs...); addErr != nil {
		cleanupNote := cleanupFailedJoin(ctx, env, req.Host, func(msg string) {
			emit(82, "node_add", msg)
		})
		detail := fmt.Sprintf("pcs cluster node add failed: %v", addErr)
		if t := tail(out); t != "" {
			detail = fmt.Sprintf("pcs cluster node add failed: %v: %s", addErr, t)
		}
		if cleanupNote != "" {
			detail += " (" + cleanupNote + ")"
		}
		return failStep("node_add", CodeNodeAddFailed, detail, 82, []string{
			"sudo pcs cluster stop " + req.Host,
			"sudo pcs host deauth " + req.Host,
			"sudo pcs status",
		})
	}
	setStep("node_add", StepDone, "node added and started")

	// Verify joiner is Online in `pcs status`.
	setStep("verify_online", StepRunning, "")
	emit(92, "verify_online", "waiting for "+req.Host+" to report Online in pcs status")
	verified := false
	var verifyDetail string
	for attempt := 0; attempt < opt.VerifyAttempts; attempt++ {
		if attempt > 0 {
			opt.Sleep(opt.VerifyInterval)
		}
		cur := ProbePacemaker(ctx, env.Runner)
		ok, reason := verifyNodeOnline(cur, req.Host)
		if ok {
			verified = true
			verifyDetail = reason
			break
		}
		verifyDetail = reason
	}
	if !verified {
		cleanupNote := cleanupFailedJoin(ctx, env, req.Host, func(msg string) {
			emit(92, "verify_online", msg)
		})
		if cleanupNote != "" {
			verifyDetail += " (" + cleanupNote + ")"
		}
		return failStep("verify_online", CodeNodeVerifyFailed, verifyDetail, 92, []string{
			"sudo pcs cluster stop " + req.Host,
			"sudo pcs host deauth " + req.Host,
			"sudo pcs status",
		})
	}
	setStep("verify_online", StepDone, verifyDetail)

	if err := recordSuccessfulJoin(env.DataDir, joinRecord{
		Host:        req.Host,
		Address:     req.Address,
		ClusterName: st.ClusterName,
		JoinedAt:    opt.Now().UTC(),
	}); err != nil {
		emit(98, "verify_online", "warning: could not persist join record: "+err.Error())
	}

	status.State = SetupDone
	emit(100, "done", fmt.Sprintf("node %s joined and online: %s", req.Host, verifyDetail))
	return cloneJoinStatus(status), nil
}

// cleanupFailedJoin leaves the failed joiner stopped and untrusted while
// never running `--all`, `destroy`, or modifying surviving members.
func cleanupFailedJoin(ctx context.Context, env ClusterEnv, host string, logFn func(string)) string {
	notes := []string{}
	if _, err := env.run(ctx, 30*time.Second, "pcs", "cluster", "stop", host); err != nil {
		logFn(fmt.Sprintf("cleanup: pcs cluster stop %s returned error: %v", host, err))
		notes = append(notes, "stop "+host+" failed")
	} else {
		logFn(fmt.Sprintf("cleanup: stopped cluster services on joiner %s", host))
		notes = append(notes, "joiner stopped")
	}
	if _, err := env.run(ctx, 30*time.Second, "pcs", "host", "deauth", host); err != nil {
		logFn(fmt.Sprintf("cleanup: pcs host deauth %s returned error: %v", host, err))
		notes = append(notes, "deauth "+host+" failed")
	} else {
		logFn(fmt.Sprintf("cleanup: removed pcsd auth for joiner %s", host))
		notes = append(notes, "joiner untrusted")
	}
	return strings.Join(notes, ", ")
}

func cloneJoinStatus(s NodeJoinStatus) NodeJoinStatus {
	s.Steps = append([]SetupStep{}, s.Steps...)
	s.Log = append([]string{}, s.Log...)
	s.CommandsRemaining = append([]string{}, s.CommandsRemaining...)
	return s
}

func codedErrorCode(err error, fallback string) string {
	var c interface{ Code() string }
	if errors.As(err, &c) && c.Code() != "" {
		return c.Code()
	}
	return fallback
}

func (e ClusterEnv) lookupHost(ctx context.Context, host string) ([]string, error) {
	if e.LookupHost != nil {
		return e.LookupHost(ctx, host)
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

func (e ClusterEnv) lookupAddr(ctx context.Context, addr string) ([]string, error) {
	if e.LookupAddr != nil {
		return e.LookupAddr(ctx, addr)
	}
	return net.DefaultResolver.LookupAddr(ctx, addr)
}

func (e ClusterEnv) dialCheck(ctx context.Context, network, addr string) error {
	if e.DialCheck != nil {
		return e.DialCheck(ctx, network, addr)
	}
	return defaultDialCheck(ctx, network, addr)
}

func (e ClusterEnv) backupDir() string {
	if strings.TrimSpace(e.BackupDir) != "" {
		return strings.TrimSpace(e.BackupDir)
	}
	if strings.TrimSpace(e.DataDir) != "" {
		return filepath.Join(strings.TrimSpace(e.DataDir), "ha-backups")
	}
	return ""
}

type corosyncNodeEntry struct {
	Name string
	Addr string
}

func readCorosyncNodes(path string) ([]corosyncNodeEntry, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var nodes []corosyncNodeEntry
	port := defaultCorosyncPort
	inNode := false
	var cur corosyncNodeEntry
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "mcastport:") {
			if val := strings.TrimSpace(strings.TrimPrefix(line, "mcastport:")); val != "" {
				port = val
			}
		}
		if line == "node {" || strings.HasPrefix(line, "node{") {
			inNode = true
			cur = corosyncNodeEntry{}
			continue
		}
		if inNode && line == "}" {
			if cur.Name != "" || cur.Addr != "" {
				nodes = append(nodes, cur)
			}
			inNode = false
			continue
		}
		if inNode {
			if strings.HasPrefix(line, "name:") {
				cur.Name = strings.TrimSpace(strings.TrimPrefix(line, "name:"))
			} else if strings.HasPrefix(line, "ring0_addr:") {
				cur.Addr = strings.TrimSpace(strings.TrimPrefix(line, "ring0_addr:"))
			}
		}
	}
	return nodes, port, nil
}

func sameHostName(a, b string) bool {
	a = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(a), "."))
	b = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(b), "."))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	aShort, _, _ := strings.Cut(a, ".")
	bShort, _, _ := strings.Cut(b, ".")
	return aShort != "" && aShort == bShort
}

func findHostInCluster(req NodeJoinRequest, st PacemakerStatus, coroNodes []corosyncNodeEntry) string {
	for _, n := range st.NodeNames {
		if sameHostName(n, req.Host) {
			return fmt.Sprintf("host %s is already a Pacemaker cluster member", req.Host)
		}
	}
	for _, n := range st.NodeStates {
		if sameHostName(n.Name, req.Host) {
			return fmt.Sprintf("host %s is already present in Pacemaker status", req.Host)
		}
	}
	for _, n := range coroNodes {
		if sameHostName(n.Name, req.Host) {
			return fmt.Sprintf("host %s is already configured in corosync.conf", req.Host)
		}
		if req.Address != "" && n.Addr != "" && strings.EqualFold(strings.TrimSpace(n.Addr), req.Address) {
			return fmt.Sprintf("address %s is already used by node %s in corosync.conf", req.Address, n.Name)
		}
	}
	return ""
}

func checkDNSCoherent(ctx context.Context, env ClusterEnv, host, explicitAddr string) (string, error) {
	ips, err := env.lookupHost(ctx, host)
	if err != nil {
		return "", fmt.Errorf("forward DNS lookup failed for %s: %w", host, err)
	}
	parsed := filterValidNodeIPs(ips)
	if len(parsed) == 0 {
		return "", fmt.Errorf("forward DNS lookup for %s returned no valid unicast IP addresses", host)
	}

	targetIP := parsed[0]
	if explicitAddr != "" {
		matched := false
		for _, p := range parsed {
			if p == explicitAddr {
				matched = true
				break
			}
		}
		if !matched {
			return "", fmt.Errorf(
				"explicit address %s does not match forward DNS for %s, which resolves to %s; "+
					"add the line \"%s %s\" to /etc/hosts on every node (it also answers the reverse lookup) "+
					"or fix the DNS record: a cluster name that resolves elsewhere makes the pcsd handshake untrustworthy",
				explicitAddr, host, strings.Join(parsed, ", "), explicitAddr, host)
		}
		targetIP = explicitAddr
	}

	ptrs, err := env.lookupAddr(ctx, targetIP)
	if err != nil {
		return "", fmt.Errorf("reverse DNS lookup failed for %s: %w", targetIP, err)
	}
	if len(ptrs) == 0 {
		return "", fmt.Errorf("reverse DNS lookup for %s returned no PTR records", targetIP)
	}
	for _, ptr := range ptrs {
		if sameHostName(ptr, host) {
			return targetIP, nil
		}
	}
	return "", fmt.Errorf("reverse DNS for %s (%s) does not match hostname %s", targetIP, strings.Join(ptrs, ", "), host)
}

func checkLocalTimeSync(ctx context.Context, env ClusterEnv) error {
	out, err := env.run(ctx, 5*time.Second, "timedatectl", "show", "-p", "NTPSynchronized", "--value")
	if err == nil && strings.EqualFold(strings.TrimSpace(string(out)), "yes") {
		return nil
	}
	cout, cerr := env.run(ctx, 5*time.Second, "chronyc", "tracking")
	if cerr == nil {
		lower := strings.ToLower(string(cout))
		if strings.Contains(lower, "leap status") && strings.Contains(lower, "normal") &&
			!strings.Contains(lower, "not synchronised") && !strings.Contains(lower, "not synchronized") {
			return nil
		}
	}
	return errors.New("NTP time synchronization is not active (timedatectl/chronyc not synchronized)")
}

type localClusterVersions struct {
	PCS       string
	Corosync  string
	Pacemaker string
}

type semVer struct {
	Major int
	Minor int
	Patch int
}

var semVerRE = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)

func parseSemVer(raw string) (semVer, string, bool) {
	m := semVerRE.FindStringSubmatch(raw)
	if len(m) < 3 {
		return semVer{}, "", false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return semVer{}, "", false
	}
	var patch int
	verStr := fmt.Sprintf("%d.%d", maj, min)
	if len(m) >= 4 && m[3] != "" {
		patch, _ = strconv.Atoi(m[3])
		verStr = fmt.Sprintf("%d.%d.%d", maj, min, patch)
	}
	return semVer{Major: maj, Minor: min, Patch: patch}, verStr, true
}

func readLocalClusterVersions(ctx context.Context, env ClusterEnv) (localClusterVersions, error) {
	pcsOut, err := env.run(ctx, 5*time.Second, "pcs", "--version")
	if err != nil {
		return localClusterVersions{}, fmt.Errorf("cannot determine local pcs version: %w", err)
	}
	_, pcsVer, ok := parseSemVer(string(pcsOut))
	if !ok {
		return localClusterVersions{}, fmt.Errorf("cannot parse local pcs version: %q", strings.TrimSpace(string(pcsOut)))
	}

	coroOut, err := env.run(ctx, 5*time.Second, "corosync", "-v")
	if err != nil {
		return localClusterVersions{}, fmt.Errorf("cannot determine local corosync version: %w", err)
	}
	_, coroVer, ok := parseSemVer(string(coroOut))
	if !ok {
		return localClusterVersions{}, fmt.Errorf("cannot parse local corosync version: %q", strings.TrimSpace(string(coroOut)))
	}

	pmOut, err := env.run(ctx, 5*time.Second, "pacemakerd", "--version")
	if err != nil {
		return localClusterVersions{}, fmt.Errorf("cannot determine local pacemaker version: %w", err)
	}
	_, pmVer, ok := parseSemVer(string(pmOut))
	if !ok {
		return localClusterVersions{}, fmt.Errorf("cannot parse local pacemaker version: %q", strings.TrimSpace(string(pmOut)))
	}

	return localClusterVersions{PCS: pcsVer, Corosync: coroVer, Pacemaker: pmVer}, nil
}

func checkVersionsCompatible(local localClusterVersions, joiner JoinerProbeResult) error {
	lpcs, _, ok := parseSemVer(local.PCS)
	if !ok {
		return errors.New("invalid local pcs version")
	}
	jpcs, jpcsStr, ok := parseSemVer(joiner.PCSVersion)
	if !ok {
		return fmt.Errorf("joiner pcs version is unavailable or invalid (%q)", joiner.PCSVersion)
	}
	if lpcs.Major != jpcs.Major || lpcs.Minor != jpcs.Minor {
		return fmt.Errorf("incompatible pcs versions: cluster %s vs joiner %s", local.PCS, jpcsStr)
	}

	lcoro, _, ok := parseSemVer(local.Corosync)
	if !ok {
		return errors.New("invalid local corosync version")
	}
	if joiner.CorosyncVersion != "" || !joiner.PartialVersions {
		jcoro, jcoroStr, ok := parseSemVer(joiner.CorosyncVersion)
		if !ok {
			return fmt.Errorf("joiner corosync version is unavailable or invalid (%q)", joiner.CorosyncVersion)
		}
		if lcoro.Major != jcoro.Major {
			return fmt.Errorf("incompatible corosync versions: cluster %s vs joiner %s", local.Corosync, jcoroStr)
		}
	}

	lpm, _, ok := parseSemVer(local.Pacemaker)
	if !ok {
		return errors.New("invalid local pacemaker version")
	}
	if joiner.PacemakerVersion != "" || !joiner.PartialVersions {
		jpm, jpmStr, ok := parseSemVer(joiner.PacemakerVersion)
		if !ok {
			return fmt.Errorf("joiner pacemaker version is unavailable or invalid (%q)", joiner.PacemakerVersion)
		}
		if lpm.Major != jpm.Major || lpm.Minor != jpm.Minor {
			return fmt.Errorf("incompatible pacemaker versions: cluster %s vs joiner %s", local.Pacemaker, jpmStr)
		}
	}

	return nil
}

func probeJoinerNode(ctx context.Context, env ClusterEnv, host, targetIP string) (JoinerProbeResult, error) {
	if env.ProbeJoiner != nil {
		return env.ProbeJoiner(ctx, host, targetIP)
	}
	return defaultProbeJoiner(ctx, env, host, targetIP)
}

func defaultProbeJoiner(ctx context.Context, env ClusterEnv, host, targetIP string) (JoinerProbeResult, error) {
	data, err := os.ReadFile(env.PcsKnownHosts)
	if errors.Is(err, fs.ErrNotExist) {
		return JoinerProbeResult{}, newCodedError(CodeHostAuthMissing, "pcsd known-hosts does not exist: authenticate "+host+" first")
	}
	if err != nil {
		return JoinerProbeResult{}, newCodedError(CodeHostAuthUnknown, "pcsd known-hosts could not be read: "+err.Error())
	}
	var kh struct {
		KnownHosts map[string]struct {
			Token string `json:"token"`
		} `json:"known_hosts"`
	}
	if json.Unmarshal(data, &kh) != nil || kh.KnownHosts == nil {
		return JoinerProbeResult{}, newCodedError(CodeHostAuthUnknown, "pcsd known-hosts is malformed")
	}
	entry, ok := kh.KnownHosts[host]
	if !ok || entry.Token == "" {
		return JoinerProbeResult{}, newCodedError(CodeHostAuthMissing, "pcs host auth has not been performed for "+host)
	}

	// The token only travels over a connection pinned to an identity the
	// administrator approved. Nothing is learned here: without an approved
	// identity the probe stops before any connection is made.
	expectedFP, err := approvedPCSDPin(env, host)
	if err != nil {
		return JoinerProbeResult{}, err
	}

	client := pinnedPCSDClientWithDialer(expectedFP, env.pcsdDialContext)

	baseURL := "https://" + net.JoinHostPort(targetIP, pcsdDialPort)
	status, body, err := doPCSDProbeGET(ctx, client, baseURL+"/remote/check_host", entry.Token, host)
	if err != nil {
		return JoinerProbeResult{}, err
	}
	if status == http.StatusOK {
		return parsePCSDCheckHost(body, host)
	}
	if status != http.StatusNotFound {
		return JoinerProbeResult{}, fmt.Errorf("pcsd probe to %s returned HTTP %d", host, status)
	}

	// Fallback for older pcsd releases without /remote/check_host.
	status, body, err = doPCSDProbeGET(ctx, client, baseURL+"/remote/status?version=2&skip_auth_check=1", entry.Token, host)
	if err != nil {
		return JoinerProbeResult{}, err
	}
	if status != http.StatusOK {
		return JoinerProbeResult{}, fmt.Errorf("pcsd probe to %s returned HTTP %d", host, status)
	}
	return parsePCSDStatusV2(body, host)
}

// pinnedPCSDClient returns the HTTPS client used to talk to a node's pcsd.
// pcsd presents a self-signed per-node certificate, so the standard chain
// verification cannot apply: the leaf must match the administrator-approved
// SHA-256 fingerprint on the same handshake that later carries the token
// (pcsdPinnedTLSConfig). The request fails closed when the pin is missing or
// does not match, and redirects are refused so the token cookie is never
// replayed to another URL.
func pinnedPCSDClient(expectedFP string) *http.Client {
	return pinnedPCSDClientWithDialer(expectedFP, nil)
}

func pinnedPCSDClientWithDialer(expectedFP string, dialContext func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	tr := &http.Transport{
		TLSClientConfig: pcsdPinnedTLSConfig(expectedFP),
	}
	if dialContext != nil {
		tr.DialContext = dialContext
	}
	return &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: tr,
	}
}

func doPCSDProbeGET(ctx context.Context, client *http.Client, url, token, host string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.AddCookie(&http.Cookie{Name: "token", Value: token})

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("pcsd probe to %s failed: %w", host, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, nil, newCodedError(CodeHostAuthMissing, "pcsd rejected stored token for "+host)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func parsePCSDCheckHost(body []byte, host string) (JoinerProbeResult, error) {
	var payload struct {
		Services map[string]struct {
			Running bool   `json:"running"`
			Version string `json:"version"`
		} `json:"services"`
		ClusterConfigExists bool `json:"cluster_configuration_exists"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return JoinerProbeResult{}, fmt.Errorf("invalid pcsd check_host JSON from %s: %w", host, err)
	}
	pcsSvc := payload.Services["pcsd"]
	coroSvc := payload.Services["corosync"]
	pmSvc := payload.Services["pacemaker"]

	res := JoinerProbeResult{
		PCSVersion:       strings.TrimSpace(pcsSvc.Version),
		CorosyncVersion:  strings.TrimSpace(coroSvc.Version),
		PacemakerVersion: strings.TrimSpace(pmSvc.Version),
		HasCorosyncConf:  payload.ClusterConfigExists,
		HasCIB:           payload.ClusterConfigExists,
		ClusterActive:    coroSvc.Running || pmSvc.Running,
	}
	res.PartialVersions = res.CorosyncVersion == "" || res.PacemakerVersion == ""
	return res, nil
}

func parsePCSDStatusV2(body []byte, host string) (JoinerProbeResult, error) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return JoinerProbeResult{}, fmt.Errorf("invalid pcsd status JSON from %s: %w", host, err)
	}

	res := JoinerProbeResult{PartialVersions: true}
	if avail, ok := raw["node_available"].(bool); ok && !avail {
		res.HasCorosyncConf = true
	}
	if cname, ok := raw["cluster_name"].(string); ok && strings.TrimSpace(cname) != "" {
		res.HasCorosyncConf = true
	}
	if b, ok := raw["corosync"].(bool); ok && b {
		res.ClusterActive = true
	}
	if b, ok := raw["pacemaker"].(bool); ok && b {
		res.ClusterActive = true
	}
	if nodeObj, ok := raw["node"].(map[string]any); ok {
		if b, ok := nodeObj["corosync"].(bool); ok && b {
			res.ClusterActive = true
		}
		if b, ok := nodeObj["pacemaker"].(bool); ok && b {
			res.ClusterActive = true
		}
	}
	res.PCSVersion = extractPCSDVersion(raw["pcsd_version"])
	return res, nil
}

func extractPCSDVersion(v any) string {
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv)
	case []any:
		parts := make([]string, 0, len(tv))
		for _, item := range tv {
			switch n := item.(type) {
			case float64:
				parts = append(parts, strconv.Itoa(int(n)))
			case int:
				parts = append(parts, strconv.Itoa(n))
			case string:
				parts = append(parts, strings.TrimSpace(n))
			}
		}
		return strings.Join(parts, ".")
	default:
		return ""
	}
}

func checkClusterHealthy(env ClusterEnv, st PacemakerStatus) error {
	if st.State != StateObserved {
		if len(st.Blockers) > 0 {
			return fmt.Errorf("cluster is not healthy (%s: %s)", st.State, strings.Join(st.Blockers, ", "))
		}
		return fmt.Errorf("cluster is not healthy (state=%s)", st.State)
	}
	if st.Quorum == nil || !*st.Quorum {
		return errors.New("cluster does not have quorum")
	}
	if AnyOperationRunning() || (env.ActiveJobs != nil && env.ActiveJobs()) {
		return errors.New("another cluster operation or HA job is currently in progress")
	}
	return nil
}

func checkJoinReachability(ctx context.Context, env ClusterEnv, targetIP, corosyncPort string, coroNodes []corosyncNodeEntry) error {
	if corosyncPort == "" {
		corosyncPort = defaultCorosyncPort
	}
	if err := env.dialCheck(ctx, "tcp", net.JoinHostPort(targetIP, pcsdPort)); err != nil {
		return fmt.Errorf("pcsd port %s unreachable on %s: %w", pcsdPort, targetIP, err)
	}
	if err := env.dialCheck(ctx, "udp", net.JoinHostPort(targetIP, corosyncPort)); err != nil {
		return fmt.Errorf("corosync port %s unreachable on %s: %w", corosyncPort, targetIP, err)
	}
	for _, member := range coroNodes {
		addr := strings.TrimSpace(member.Addr)
		if addr == "" {
			continue
		}
		if err := env.dialCheck(ctx, "tcp", net.JoinHostPort(addr, pcsdPort)); err != nil {
			return fmt.Errorf("cluster member %s (%s) pcsd port %s unreachable: %w", member.Name, addr, pcsdPort, err)
		}
	}
	return nil
}

func captureClusterBackupForOp(ctx context.Context, env ClusterEnv, op, prefix, host, clusterName string, now time.Time) (string, error) {
	baseDir := env.backupDir()
	if baseDir == "" {
		return "", errors.New("backup directory is not configured")
	}
	cib, err := env.run(ctx, 15*time.Second, "pcs", "cluster", "cib")
	if err != nil || len(strings.TrimSpace(string(cib))) == 0 {
		return "", fmt.Errorf("failed to capture live CIB backup: %v", err)
	}
	corosyncBytes, err := os.ReadFile(env.CorosyncConf)
	if err != nil || len(strings.TrimSpace(string(corosyncBytes))) == 0 {
		return "", fmt.Errorf("failed to read corosync.conf for backup: %v", err)
	}

	dir := filepath.Join(baseDir, fmt.Sprintf("%s-%s-%s", prefix, host, now.UTC().Format("20060102T150405.000Z")))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("cannot create backup directory: %w", err)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "cib.xml"), cib, 0o600); err != nil {
		return "", fmt.Errorf("cannot write CIB backup: %w", err)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "corosync.conf"), corosyncBytes, 0o600); err != nil {
		return "", fmt.Errorf("cannot write corosync.conf backup: %w", err)
	}
	meta, _ := json.MarshalIndent(map[string]any{
		"operation":    op,
		"target_host":  host,
		"cluster_name": clusterName,
		"captured_at":  now.UTC().Format(time.RFC3339),
	}, "", "  ")
	if err := WriteFileAtomic(filepath.Join(dir, "metadata.json"), meta, 0o600); err != nil {
		return "", fmt.Errorf("cannot write backup metadata: %w", err)
	}
	return dir, nil
}

func verifyNodeOnline(st PacemakerStatus, host string) (bool, string) {
	if st.State != StateObserved && st.State != StateBlocked {
		return false, "pacemaker state is " + st.State
	}
	if st.Quorum == nil || !*st.Quorum {
		return false, "cluster has lost quorum"
	}
	for _, n := range st.NodeStates {
		if sameHostName(n.Name, host) {
			if n.Online {
				return true, fmt.Sprintf("%s online, %d/%d nodes online, quorum ok", n.Name, st.NodesOnline, st.NodesConfigured)
			}
			return false, fmt.Sprintf("node %s is configured but offline", n.Name)
		}
	}
	return false, fmt.Sprintf("node %s not yet present in pcs status", host)
}

func joinsPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(strings.TrimSpace(dataDir), "ha-cluster-joins.json")
}

func loadJoins(dataDir string) persistedJoins {
	p := joinsPath(dataDir)
	if p == "" {
		return persistedJoins{}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return persistedJoins{}
	}
	var out persistedJoins
	if json.Unmarshal(data, &out) != nil {
		return persistedJoins{}
	}
	return out
}

func recordSuccessfulJoin(dataDir string, rec joinRecord) error {
	_ = clearRemovalRecord(dataDir, rec.Host)
	p := joinsPath(dataDir)
	if p == "" {
		return nil
	}
	cur := loadJoins(dataDir)
	next := make([]joinRecord, 0, len(cur.Joins)+1)
	replaced := false
	for _, existing := range cur.Joins {
		if sameHostName(existing.Host, rec.Host) {
			next = append(next, rec)
			replaced = true
		} else {
			next = append(next, existing)
		}
	}
	if !replaced {
		next = append(next, rec)
	}
	data, err := json.MarshalIndent(persistedJoins{Joins: next}, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(p, data, 0o600)
}

func clearJoinRecord(dataDir, host string) error {
	p := joinsPath(dataDir)
	if p == "" {
		return nil
	}
	cur := loadJoins(dataDir)
	if len(cur.Joins) == 0 {
		return nil
	}
	next := make([]joinRecord, 0, len(cur.Joins))
	changed := false
	for _, existing := range cur.Joins {
		if sameHostName(existing.Host, host) {
			changed = true
			continue
		}
		next = append(next, existing)
	}
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(persistedJoins{Joins: next}, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(p, data, 0o600)
}

func isIdempotentJoin(env ClusterEnv, req NodeJoinRequest, st PacemakerStatus) bool {
	if st.State != StateObserved || st.Quorum == nil || !*st.Quorum {
		return false
	}
	online := false
	for _, n := range st.NodeStates {
		if sameHostName(n.Name, req.Host) && n.Online {
			online = true
			break
		}
	}
	if !online {
		return false
	}
	joins := loadJoins(env.DataDir)
	for _, rec := range joins.Joins {
		if !sameHostName(rec.Host, req.Host) {
			continue
		}
		if rec.ClusterName != "" && st.ClusterName != "" && rec.ClusterName != st.ClusterName {
			continue
		}
		if req.Address != "" && rec.Address != "" && !strings.EqualFold(req.Address, rec.Address) {
			continue
		}
		return true
	}
	return false
}
