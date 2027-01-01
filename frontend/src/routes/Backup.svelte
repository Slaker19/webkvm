<script>
  import { zimaOS } from '$lib/platform.js';
  import { backupFailure, importWarning } from '$lib/apiErrors.js';
  import { SvelteMap } from 'svelte/reactivity';
  /**
   * Backup — multi-target / per-VM / schedule / manual cleanup.
   *
   * The Phase 1.7-bis-backup rewrite drops the global retention
   * policy. Backups accumulate on disk; the operator deletes them
   * by hand from the Files tab. Schedules are configured via a
   * visual cron picker instead of a raw 5-field string. Each
   * target also gets a VM selector so you can back up "all VMs",
   * "only these N VMs", or "every VM except these".
   */
  import { onMount, onDestroy } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { navigate } from '$lib/router.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Label } from '$lib/components/ui/label';
  import { Card } from '$lib/components/ui/card';
  import { Skeleton } from '$lib/components/ui/skeleton';
  import EmptyState from '$lib/components/EmptyState.svelte';
  import BackupFileBrowser from '$lib/components/BackupFileBrowser.svelte';
  import RemoteFolderBrowser from '$lib/components/RemoteFolderBrowser.svelte';
  import * as Dialog from '$lib/components/ui/dialog';
  import Icon from '$lib/components/Icon.svelte';
  import { Loader2 } from '@lucide/svelte';
  import PageHeader from '$lib/components/PageHeader.svelte';
  import Alert from '$lib/components/Alert.svelte';
  import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
  import AddScheduleDialog from '$lib/components/AddScheduleDialog.svelte';
  import Switch from '$lib/components/Switch.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import ProgressBar from '$lib/components/ProgressBar.svelte';
  import { tasks, upsertTask, finishTask } from '$lib/stores/tasks.svelte.js';
  import { progressLabel } from '$lib/progress.js';
  import { colorForKey } from '$lib/utils/chartColors.js';
  import { t } from '../lib/i18n.svelte.js';
  import { purposeLabel, vmDiskPools, containerPools } from '$lib/purpose.js';

  let targets = $state([]);
  let schedules = $state([]);
  let editingSchedule = $state(null);
  let verifyResults = $state([]);
  let latestVerifyResults = $derived.by(() => {
    const latest = new SvelteMap();
    for (const result of verifyResults) {
      const previous = latest.get(result.vm);
      if (!previous || (result.started_at || '') > (previous.started_at || '')) {
        latest.set(result.vm, result);
      }
    }
    return [...latest.values()];
  });
  const OUTCOMES = {
    passed: 'backup.outcomePassed',
    partial: 'backup.outcomePartial',
    failed: 'backup.outcomeFailed',
    unsupported: 'backup.outcomeUnsupported',
  };
  const outcomeLabel = (outcome) => (OUTCOMES[outcome] ? t(OUTCOMES[outcome]) : outcome);
  let verifyError = $state('');
  let verifyLoading = $state(true);
  let jobs = $state([]);
  // filesByTarget keeps the per-target backup archive list so the
  // Files tab can render without re-hitting the API on every tab
  // switch. Keyed by target ID; an entry of `null` means "not yet
  // loaded" (we lazy-load on first visit).
  let filesByTarget = $state({});
  // configByTarget holds the stable "latest configuration" snapshot
  // info for each target ({filename, size, modified} | null).
  let configByTarget = $state({});
  // chainsByTarget holds incremental backup chains per target.
  let chainsByTarget = $state({});
  let vms = $state([]);
  let vmsLoaded = $state(false);
  let loading = $state(true);
  let loadError = $state('');
  let activeTab = $state('targets');
  let systemBackupsList = $state({ mounted: false, backups: [] });
  let systemBackupsLoading = $state(false);
  let showSystemBackupConfirm = $state(false);
  let systemBackupLoading = $state(false);

  // Add target form (also reused for Edit, driven by editingTarget)
  let showAddTarget = $state(false);
  let editingTarget = $state(null); // null = add mode, otherwise the target being edited
  let newTargetName = $state('');
  let newTargetType = $state('local');
  let newTargetPath = $state('');
  let newTargetHost = $state('');
  let newTargetPort = $state(22);
  let newTargetUsername = $state('');
  let newTargetPassword = $state('');
  let newTargetSSHKeyPath = $state('');
  // NFS/SMB: remote export path (NFS) or share name (SMB). When Host is
  // also set, WebKVM mounts the share itself (see backupstore/net_mount.go)
  // instead of assuming it's already mounted via fstab/systemd.
  let newTargetSourceDir = $state('');
  function joinPath(base, sub) {
    return sub ? base.replace(/\/+$/, '') + '/' + sub : base;
  }
  // S3 (TargetS3, V13-BCK-06)
  let newTargetEndpoint = $state('');
  let newTargetBucket = $state('');
  let newTargetRegion = $state('');
  let newTargetAccessKey = $state('');
  let newTargetSecretKey = $state('');
  // PBS (Proxmox Backup Server)
  let newTargetRepository = $state('');
  let newTargetNamespace = $state('');
  let newTargetFingerprint = $state('');
  let newTargetAuthID = $state('');
  let newTargetBackupID = $state('');
  let newTargetEncryptionKey = $state('');
  // Archive encryption of the non-PBS targets (same encryption_key field).
  let newTargetEncrypt = $state(false);
  const MIN_PASSPHRASE = 12;
  // SFTP strict host-key allowlist (V13-BCK-05): one fingerprint per
  // line, e.g. "ssh-ed25519 SHA256:ABC…".
  let newTargetKnownHosts = $state('');
  // Per-target verify-on-write (V13-BCK-04): after a successful
  // upload, re-read the archive and checksum it; on mismatch the job
  // fails and the corrupt remote copy is purged.
  let newTargetVerifyOnWrite = $state(false);
  // Compression codec for KVM VM data archives: 'zstd' (default) or
  // 'gzip'. ZstdLevel (1..22, 0 = codec default) only applies to zstd.
  let newTargetCompression = $state('zstd');
  let newTargetZstdLevel = $state(0);
  let newTargetVMFilter = $state('all');
  let newTargetVMIDs = $state([]);
  // Chosen earlier, and deleted since then.
  let goneTargetVMIDs = $derived(
    vmsLoaded ? newTargetVMIDs.filter((id) => !vms.some((vm) => vm.id === id)) : []
  );
  // Backup-by-group policy — VMFilter="groups" selects every VM
  // belonging to one of these groups (e.g. "any VM in group prod → S3").
  let newTargetVMGroups = $state([]);
  let availableGroups = $state([]);
  const allGroups = $derived.by(() => {
    const map = new SvelteMap();
    for (const g of availableGroups) {
      if (g && g.name) map.set(g.name, g);
    }
    for (const vm of vms) {
      if (Array.isArray(vm.groups)) {
        for (const name of vm.groups) {
          if (name && !map.has(name)) {
            // Groups without a colour of their own (from the backend) fall
            // back to a deterministic pick from the shared categorical
            // palette instead of the same fixed violet for every group.
            map.set(name, { name, color: colorForKey(name) });
          }
        }
      }
    }
    return Array.from(map.values());
  });
  let newTargetEnabled = $state(true);
  // Retention: 0 = keep everything. newTargetRetentionKeepLast / KeepDays
  // are the "Conservar últimas N / N días" values (0 = unlimited). The
  // keep-daily/weekly/monthly tiers (V13-BCK-03) keep the N newest runs
  // per UTC day / ISO week / calendar month.
  let newTargetRetentionKeepLast = $state(0);
  let newTargetRetentionKeepDays = $state(0);
  let newTargetRetentionKeepDaily = $state(0);
  let newTargetRetentionKeepWeekly = $state(0);
  let newTargetRetentionKeepMonthly = $state(0);
  let testing = $state(false);
  let testResult = $state(null); // {ok, message} | null
  // editSaving is true while a create/update request is in flight;
  // disables the confirm button to avoid double-submits on slow links.
  let editSaving = $state(false);

  // Add schedule form lives in AddScheduleDialog.svelte; Backup only
  // keeps the trigger flag.
  let showAddSchedule = $state(false);

  // Search box for the VM selector. Filtering the full list client-
  // side is fine — we don't expect more than a few dozen VMs on a
  // single host.
  let vmSearch = $state('');

  let confirmDeleteTarget = $state(null);
  let confirmDeleteSchedule = $state(null);
  let confirmDeleteFile = $state(null); // { targetId, filename }
  let askDeleteRun = $state(null); // { targetId, suffix }
  let askDeleteConfigState = $state(null); // { targetId }
  let runningBackups = $state({});
  let pruningTargets = $state({});
  let filesLoading = $state({}); // targetId -> bool
  let configVerifying = $state({}); // targetId -> bool

  // --- Live progress (async backup / restore jobs) ---------------
  // activeBackup tracks the in-flight "Backup now" job per target.
  // activeRestore tracks the in-flight restore-as-VM job. Both are
  // kept in sync by polling GET /api/backup/jobs while they run.
  function batchLabel(job) {
    if (job.outcome === 'partial') return t('backup.batchPartial');
    if (job.outcome === 'cancelled') return t('backup.batchCancelled');
    return '';
  }

  let activeBackup = $state(null); // { targetId, jobId, pct, message }
  let activeRestore = $state(null); // { jobId, pct, message }
  let jobsPoller = $state(null); // setInterval id

  // A bulk restore (run/config/files) is in-flight for this target
  // when there's a running 'restore' task bound to that target.
  let restoreTasks = $derived(
    tasks.filter((x) => x.status === 'running' && x.kind === 'restore' && x.target_id)
  );

  function ensureJobsPoller() {
    if (jobsPoller) return;
    jobsPoller = setInterval(pollJobs, 1200);
  }

  function stopJobsPoller() {
    if (!jobsPoller) return;
    if (activeBackup || activeRestore) return;
    clearInterval(jobsPoller);
    jobsPoller = null;
  }

  function noteText(note) {
    const vars = { name: vmLabel(note.vm_id), snapshots: note.detail };
    if (note.code === 'snapshots_omitted') return t('backup.snapshotsOmitted', vars);
    if (note.code === 'snapshots_unsupported') return t('backup.snapshotsUnsupported', vars);
    if (note.code === 'incremental_vm_off') return t('backup.incrementalVmOff', vars);
    if (note.code === 'restore_warning') return importWarning(note.detail);
    return '';
  }

  // Unconditional stop used only by onDestroy — while this component is
  // mounted, stopJobsPoller() deliberately keeps polling across an active
  // job; once we unmount, nothing must survive.
  function forceStopJobsPoller() {
    if (!jobsPoller) return;
    clearInterval(jobsPoller);
    jobsPoller = null;
  }

  async function pollJobs() {
    let all;
    try {
      const r = await api.listBackupJobs();
      all = r.jobs || [];
    } catch {
      return; // transient network hiccup; keep polling
    }
    if (activeBackup) {
      const j = all.find((x) => x.id === activeBackup.jobId);
      if (j) {
        activeBackup = {
          ...activeBackup,
          pct: j.progress ?? 0,
          stage: j.stage || '',
          stage_vars: j.stage_vars || {},
          message: j.message || '',
        };
        if (j.status === 'success' || j.status === 'error') {
          const tgtId = activeBackup.targetId;
          const ok = j.status === 'success';
          const errMsg = [batchLabel(j), backupFailure(j.error)].filter(Boolean).join(' · ');
          finishTask('job:' + activeBackup.jobId, j.status, j.message || errMsg, j.progress ?? 100);
          activeBackup = null;
          stopJobsPoller();
          if (ok) {
            toast.success(t('backup.backupDone'));
            await load();
            await loadFiles(tgtId);
          } else {
            if (j.outcome === 'partial') {
              toast.warning(errMsg);
              await loadFiles(tgtId);
            } else toast.error(errMsg || t('backup.backupFailed'));
            await load();
          }
        }
      } else {
        // The tracked job vanished from the list entirely (e.g. a
        // server restart lost it, or its target was deleted mid-run) —
        // without this, the poller would loop forever waiting for an
        // id that will never reappear, and the Jobs tab would look
        // permanently stuck.
        finishTask('job:' + activeBackup.jobId, 'error', t('backup.backupFailed'), 0);
        activeBackup = null;
        stopJobsPoller();
        toast.error(t('backup.backupFailed'));
        await load();
      }
    }
    if (activeRestore) {
      const j = all.find((x) => x.id === activeRestore.jobId);
      if (j) {
        activeRestore = {
          ...activeRestore,
          pct: j.progress ?? 0,
          stage: j.stage || '',
          stage_vars: j.stage_vars || {},
          message: j.message || '',
        };
        if (j.status === 'success') {
          const vmId = j.vm_id || '';
          const vmName = j.vm_name || restoreForm?.name || '';
          finishTask('job:' + activeRestore.jobId, 'success', j.message || '', 100);
          activeRestore = null;
          restoreLoading = false;
          stopJobsPoller();
          restoreForm = null;
          toast.success(t('backup.restored', { name: vmName, id: vmId.slice(0, 8) }));
          for (const n of j.notes ?? []) {
            if (n.code === 'restore_warning')
              toast.warning(importWarning(n.detail), { duration: 0 });
          }
          if (vmId) navigate('/vms/' + vmId);
        } else if (j.status === 'error') {
          const errMsg = backupFailure(j.error);
          finishTask('job:' + activeRestore.jobId, 'error', errMsg, j.progress ?? 0);
          activeRestore = null;
          restoreLoading = false;
          stopJobsPoller();
          toast.error(errMsg || t('backup.restoreFailed'));
        }
      } else {
        // Same rationale as the activeBackup branch above: a vanished
        // job must not leave the poller running forever.
        finishTask('job:' + activeRestore.jobId, 'error', t('backup.restoreFailed'), 0);
        activeRestore = null;
        restoreLoading = false;
        stopJobsPoller();
        toast.error(t('backup.restoreFailed'));
      }
    }
  }

  onMount(async () => {
    void loadVerifyResults();
    await load();
  });

  async function loadVerifyResults() {
    verifyLoading = true;
    verifyError = '';
    try {
      const response = await api.backupVerifyResults();
      verifyResults = response.results || [];
    } catch (err) {
      verifyError = err.message || t('backup.verifyResultsError');
    } finally {
      verifyLoading = false;
    }
  }

  // The live-jobs poller must die with this component. The
  // global TaskCenter poller keeps the task list in sync while the user
  // is away from the Backup page; Backup's own poller only makes sense
  // while it is mounted.
  let destroyed = false;
  onDestroy(() => {
    destroyed = true;
    forceStopJobsPoller();
  });

  async function load() {
    loadError = '';
    try {
      // allSettled, not all: these back four INDEPENDENT panels. A
      // failure in any one (e.g. listVMs while libvirt is restarting)
      // used to reject the whole Promise.all and blank the other three
      // as well, so the operator saw an empty, silently wrong page
      // rather than the one thing that actually failed.
      const [targetsRes, schedulesRes, jobsRes, vmsRes, groupsRes] = await Promise.allSettled([
        api.listBackupTargets(),
        api.listBackupSchedules(),
        api.listBackupJobs(),
        api.listVMs(),
        api.listGroups(),
      ]);
      targets = targetsRes.status === 'fulfilled' ? targetsRes.value?.targets || [] : targets;
      schedules =
        schedulesRes.status === 'fulfilled' ? schedulesRes.value?.schedules || [] : schedules;
      jobs = jobsRes.status === 'fulfilled' ? jobsRes.value?.jobs || [] : jobs;
      if (vmsRes.status === 'fulfilled') {
        vms = vmsRes.value || [];
        vmsLoaded = true;
      }
      if (groupsRes.status === 'fulfilled') availableGroups = groupsRes.value?.groups || [];
      const coreResults = [targetsRes, schedulesRes, jobsRes, vmsRes];
      const failedCore = coreResults.filter((r) => r.status === 'rejected');
      if (failedCore.length === coreResults.length) {
        const firstErr = failedCore[0].reason;
        loadError = t('backup.loadFailed', { error: firstErr?.message || String(firstErr) });
      } else if (failedCore.length > 0) {
        loadError = t('backup.partialLoadFailed');
      }
      // Re-attach any in-flight backup so the per-target progress bar
      // survives navigation (activeBackup is component-local).
      for (const j of jobs) {
        if (j.status === 'running' && targets.some((t) => t.id === j.target_id)) {
          activeBackup = {
            targetId: j.target_id,
            jobId: j.id,
            pct: j.progress ?? 0,
            stage: j.stage || '',
            stage_vars: j.stage_vars || {},
            message: j.message || '',
          };
          ensureJobsPoller();
        }
      }
    } catch (err) {
      loadError = t('backup.loadFailed', { error: err?.message || String(err) });
    } finally {
      loading = false;
    }
  }

  function buildTargetBody() {
    const body = {
      name: newTargetName.trim(),
      type: newTargetType,
      vm_filter: newTargetVMFilter,
      vm_ids: newTargetVMIDs,
      vm_tags: newTargetVMGroups,
      enabled: newTargetEnabled,
      compression: newTargetCompression,
      zstd_level: newTargetCompression === 'zstd' ? newTargetZstdLevel || 0 : 0,
      retention: {
        keep_last: newTargetRetentionKeepLast || 0,
        keep_days: newTargetRetentionKeepDays || 0,
        keep_daily: newTargetRetentionKeepDaily || 0,
        keep_weekly: newTargetRetentionKeepWeekly || 0,
        keep_monthly: newTargetRetentionKeepMonthly || 0,
      },
    };
    if (newTargetType !== 'pbs') {
      body.path = newTargetPath.trim();
    }
    if (newTargetType === 'sftp') {
      body.host = newTargetHost.trim();
      body.port = newTargetPort || 22;
      body.username = newTargetUsername.trim();
      if (newTargetPassword) body.password = newTargetPassword;
      if (newTargetSSHKeyPath.trim()) body.ssh_key_path = newTargetSSHKeyPath.trim();
      const known = newTargetKnownHosts
        .split(/[\n,;]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      if (known.length) body.known_hosts = known;
      body.verify_on_write = newTargetVerifyOnWrite;
    } else if (newTargetType === 'nfs' || newTargetType === 'smb') {
      // Host+source_dir set = WebKVM mounts the share itself. Leaving
      // both empty keeps the legacy behaviour (path already mounted by
      // the operator via fstab/systemd).
      if (newTargetHost.trim()) {
        body.host = newTargetHost.trim();
        body.source_dir = newTargetSourceDir.trim();
        if (newTargetType === 'smb' && newTargetUsername.trim()) {
          body.username = newTargetUsername.trim();
          if (newTargetPassword) body.password = newTargetPassword;
        }
      }
    } else if (newTargetType === 's3') {
      // Path is the optional object-key prefix.
      body.endpoint = newTargetEndpoint.trim();
      body.bucket = newTargetBucket.trim();
      body.region = newTargetRegion.trim();
      if (newTargetAccessKey.trim()) body.access_key = newTargetAccessKey.trim();
      if (newTargetSecretKey.trim()) body.secret_key = newTargetSecretKey.trim();
      body.verify_on_write = newTargetVerifyOnWrite;
    } else if (newTargetType === 'pbs') {
      body.repository = newTargetRepository.trim();
      body.namespace = newTargetNamespace.trim();
      body.fingerprint = newTargetFingerprint.trim();
      body.auth_id = newTargetAuthID.trim();
      body.backup_id = newTargetBackupID.trim();
      if (newTargetPassword) body.password = newTargetPassword;
      if (newTargetEncryptionKey) body.encryption_key = newTargetEncryptionKey;
    }
    if (newTargetType !== 'pbs') {
      if (newTargetEncrypt && newTargetEncryptionKey.trim()) {
        body.encryption_key = newTargetEncryptionKey.trim();
      } else if (!newTargetEncrypt && editingTarget?.encrypted) {
        body.clear_encryption = true;
      }
    }
    return body;
  }

  function validatePbsTarget() {
    const repo = newTargetRepository.trim();
    if (!repo || /\s/.test(repo)) {
      toast.error(t('backup.pbsRepositoryRequired'));
      return false;
    }
    const backupID = newTargetBackupID.trim();
    if (backupID && !/^[A-Za-z0-9._-]{1,64}$/.test(backupID)) {
      toast.error(t('backup.pbsBackupIdInvalid'));
      return false;
    }
    return true;
  }

  async function testTarget() {
    const body = buildTargetBody();
    // S3 targets treat the path as an optional object-key prefix; PBS uses repository instead of path.
    if (!body.path && body.type !== 's3' && body.type !== 'pbs') {
      toast.error(t('backup.pathRequired'));
      return;
    }
    if (body.type === 'pbs' && !validatePbsTarget()) {
      return;
    }
    testing = true;
    testResult = null;
    try {
      // The form does not know the stored secrets: the server fills them in.
      testResult = await api.testBackupTarget(
        editingTarget ? { ...body, id: editingTarget.id } : body
      );
    } catch (err) {
      testResult = { ok: false, message: err.message };
    } finally {
      testing = false;
    }
  }

  // filteredVMs is the visible list inside the Add Target dialog
  // after applying the search box. Items are sorted by name so the
  // checkboxes are stable as the user types.
  let filteredVMs = $derived.by(() => {
    const q = vmSearch.trim().toLowerCase();
    const list = q ? vms.filter((vm) => (vm.name || '').toLowerCase().includes(q)) : vms;
    return [...list].sort((a, b) => (a.name || '').localeCompare(b.name || ''));
  });

  // addTarget handles both the Add and the Edit submit. The mode
  // is dictated by editingTarget: null = add, otherwise = update.
  async function addTarget() {
    // S3 targets treat the path as an optional object-key prefix, and
    // PBS targets use repository instead of path.
    const s3 = newTargetType === 's3';
    const pbs = newTargetType === 'pbs';
    if (pbs) {
      if (!newTargetName.trim()) {
        toast.error(t('backup.nameRequired'));
        return;
      }
      if (!validatePbsTarget()) return;
    } else if (!newTargetName.trim() || (!s3 && !newTargetPath.trim())) {
      toast.error(t('backup.namePathRequired'));
      return;
    }
    if (s3 && (!newTargetBucket.trim() || (!newTargetEndpoint.trim() && !newTargetRegion.trim()))) {
      toast.error(t('backup.s3BucketRegionRequired'));
      return;
    }
    if (newTargetVMFilter === 'include' && newTargetVMIDs.length === 0) {
      toast.error(t('backup.pickAtLeastOneVm'));
      return;
    }
    if (newTargetVMFilter === 'groups' && newTargetVMGroups.length === 0) {
      toast.error(t('backup.pickAtLeastOneGroup'));
      return;
    }
    if (!pbs && newTargetEncrypt) {
      const key = newTargetEncryptionKey.trim();
      // Blank while editing keeps the stored passphrase.
      if (key ? key.length < MIN_PASSPHRASE : !editingTarget?.encrypted) {
        toast.error(t('backup.encryptionPassphraseShort', { n: MIN_PASSPHRASE }));
        return;
      }
    }
    if (editSaving) return;
    editSaving = true;
    try {
      const payload = buildTargetBody();
      if (editingTarget) {
        // The "default" target's path is pinned server-side; strip
        // it from the payload to avoid a 400 "cannot change the
        // path of the default target". The Input itself is also
        // disabled, but defence in depth.
        if (editingTarget.id === 'default') delete payload.path;
        await api.updateBackupTarget(editingTarget.id, payload);
        resetAddTarget();
        await load();
        toast.success(t('backup.targetUpdated'));
      } else {
        // New targets are always enabled server-side; drop the
        // flag so the create request stays minimal.
        delete payload.enabled;
        await api.createBackupTarget(payload);
        resetAddTarget();
        await load();
        toast.success(t('backup.targetAdded'));
      }
    } catch (err) {
      toast.error(err.message);
    } finally {
      editSaving = false;
    }
  }

  // editTarget pre-fills the form with the values of the chosen
  // target and reopens the same dialog. Called by the per-card
  // "Edit" button; not visible on the default target's card.
  function editTarget(target) {
    editingTarget = target;
    newTargetName = target.name || '';
    newTargetType = target.type || 'local';
    newTargetPath = target.path || '';
    newTargetHost = target.host || '';
    newTargetPort = target.port || 22;
    newTargetUsername = target.username || '';
    newTargetSourceDir = target.source_dir || '';
    // Secrets never come back from the API — leave blank so the
    // backend keeps the stored value (V13-BCK-06).
    newTargetPassword = '';
    newTargetSSHKeyPath = '';
    newTargetEndpoint = target.endpoint || '';
    newTargetBucket = target.bucket || '';
    newTargetRegion = target.region || '';
    newTargetAccessKey = '';
    newTargetSecretKey = '';
    newTargetRepository = target.repository || '';
    newTargetNamespace = target.namespace || '';
    newTargetFingerprint = target.fingerprint || '';
    newTargetAuthID = target.auth_id || '';
    newTargetBackupID = target.backup_id || '';
    newTargetEncryptionKey = '';
    newTargetEncrypt = target.type !== 'pbs' && !!target.encrypted;
    newTargetKnownHosts = Array.isArray(target.known_hosts)
      ? target.known_hosts.join('\n')
      : target.known_hosts || '';
    newTargetVerifyOnWrite = !!target.verify_on_write;
    newTargetCompression = target.compression || 'zstd';
    newTargetZstdLevel = target.zstd_level || 0;
    newTargetVMFilter = target.vm_filter || 'all';
    newTargetVMIDs = Array.isArray(target.vm_ids) ? [...target.vm_ids] : [];
    newTargetVMGroups = Array.isArray(target.vm_tags) ? [...target.vm_tags] : [];
    newTargetEnabled = target.enabled !== false; // default to enabled
    newTargetRetentionKeepLast = target.retention?.keep_last || 0;
    newTargetRetentionKeepDays = target.retention?.keep_days || 0;
    newTargetRetentionKeepDaily = target.retention?.keep_daily || 0;
    newTargetRetentionKeepWeekly = target.retention?.keep_weekly || 0;
    newTargetRetentionKeepMonthly = target.retention?.keep_monthly || 0;
    vmSearch = '';
    testResult = null;
    showAddTarget = true;
  }

  function clearTargetFormFields() {
    editingTarget = null;
    newTargetName = '';
    newTargetPath = '';
    newTargetType = 'local';
    newTargetHost = '';
    newTargetPort = 22;
    newTargetUsername = '';
    newTargetPassword = '';
    newTargetSSHKeyPath = '';
    newTargetSourceDir = '';
    newTargetEndpoint = '';
    newTargetBucket = '';
    newTargetRegion = '';
    newTargetAccessKey = '';
    newTargetSecretKey = '';
    newTargetRepository = '';
    newTargetNamespace = '';
    newTargetFingerprint = '';
    newTargetAuthID = '';
    newTargetBackupID = '';
    newTargetEncryptionKey = '';
    newTargetEncrypt = false;
    newTargetKnownHosts = '';
    newTargetVerifyOnWrite = false;
    newTargetVMFilter = 'all';
    newTargetVMIDs = [];
    newTargetVMGroups = [];
    newTargetEnabled = true;
    newTargetCompression = 'zstd';
    newTargetZstdLevel = 0;
    newTargetRetentionKeepLast = 0;
    newTargetRetentionKeepDays = 0;
    newTargetRetentionKeepDaily = 0;
    newTargetRetentionKeepWeekly = 0;
    newTargetRetentionKeepMonthly = 0;
    vmSearch = '';
    testResult = null;
  }

  function resetAddTarget() {
    showAddTarget = false;
    clearTargetFormFields();
  }

  // resetAddTarget covers the Confirm + Cancel paths, but the X
  // button and ESC key close the dialog through the underlying
  // bits-ui Dialog without firing onCancel. Watch the open flag
  // and clear the form on the open→closed transition so the next
  // "Add target" click doesn't inherit the previous values.
  let prevAddTargetOpen = false;
  $effect(() => {
    if (prevAddTargetOpen && !showAddTarget) {
      clearTargetFormFields();
    }
    prevAddTargetOpen = showAddTarget;
  });

  async function deleteTarget(target) {
    confirmDeleteTarget = target;
  }

  async function doDeleteTarget() {
    const target = confirmDeleteTarget;
    confirmDeleteTarget = null;
    try {
      await api.deleteBackupTarget(target.id);
      await load();
      toast.success(t('backup.targetRemoved'));
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function deleteSchedule(s) {
    confirmDeleteSchedule = s;
  }

  async function doDeleteSchedule() {
    const s = confirmDeleteSchedule;
    confirmDeleteSchedule = null;
    try {
      await api.deleteBackupSchedule(s.id);
      await load();
      toast.success(t('backup.scheduleRemoved'));
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function toggleSchedule(s) {
    try {
      await api.updateBackupSchedule(s.id, { enabled: !s.enabled });
      await load();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runBackup(target) {
    // Synchronous guard — the button's disabled state covers
    // an *already running* job, but nothing else stopped a double-click
    // during the brief await of backupNow() itself.
    if (runningBackups[target.id]) return;
    runningBackups = { ...runningBackups, [target.id]: true };
    try {
      const res = await api.backupNow(target.id);
      const job = res.job;
      if (!job || !job.id) throw new Error(res.error || t('backup.backupFailed'));
      activeBackup = {
        targetId: target.id,
        jobId: job.id,
        pct: job.progress ?? 0,
        stage: job.stage || '',
        stage_vars: job.stage_vars || {},
        message: job.message || '',
      };
      upsertTask({
        id: 'job:' + job.id,
        kind: 'backup',
        title: target.name || target.id,
        pct: job.progress ?? 0,
        stage: job.stage || '',
        stage_vars: job.stage_vars || {},
        message: job.message || '',
        status: 'running',
      });
      ensureJobsPoller();
    } catch (err) {
      toast.error(err.message);
    } finally {
      runningBackups = { ...runningBackups, [target.id]: false };
    }
  }

  async function pruneTarget(target) {
    if (!target?.id) return;
    try {
      pruningTargets = { ...pruningTargets, [target.id]: true };
      const res = await api.post(`/backup/targets/${target.id}/prune`, {});
      toast.success(t('backup.pruneSuccess', { n: res?.removed || 0 }));
      await loadFiles(target.id);
    } catch (e) {
      toast.error(e.message);
    } finally {
      pruningTargets = { ...pruningTargets, [target.id]: false };
    }
  }

  // loadFiles fetches the per-target archive list. Called lazily
  // on first visit to the Files tab and again after a backup.
  async function loadFiles(targetId) {
    filesLoading = { ...filesLoading, [targetId]: true };
    try {
      const r = await api.listBackupsOnTarget(targetId);
      filesByTarget = { ...filesByTarget, [targetId]: r.backups || [] };
      configByTarget = { ...configByTarget, [targetId]: r.config || null };
    } catch (err) {
      toast.error(t('backup.listFilesFailed', { error: err.message }));
    } finally {
      filesLoading = { ...filesLoading, [targetId]: false };
    }
    // Load incremental chains in parallel (best-effort).
    loadChains(targetId);
  }

  // V13-BCK-04: on-demand verification is ASYNC on the backend — the
  // API returns 202 immediately and the sha256 is computed in a
  // background goroutine, persisting last_verified / last_verify_error
  // onto the file. The frontend fires the request, then polls the file
  // listing until the persisted outcome (past the request time) shows
  // up, then renders it in the result dialog.
  let verifying = $state({}); // `${targetId}/${filename}` -> bool
  let verifyResult = $state(null); // { name, filename, size, modified, sha256, lastVerified }
  let syncLoading = $state({});
  let syncConfirmOpen = $state(false);
  let syncConfirmTarget = $state(null);
  let syncReport = $state(null);

  async function triggerSync(target) {
    syncLoading = { ...syncLoading, [target.id]: true };
    try {
      const res = await api.post(`/backup/targets/${target.id}/reconcile`, {});
      if (res.orphan_files?.length > 0 || res.ghost_files?.length > 0) {
        syncConfirmTarget = target;
        syncReport = res;
        syncConfirmOpen = true;
      } else {
        toast.info(t('backup.syncNoChanges'));
        await loadFiles(target.id);
      }
    } catch (e) {
      toast.error(e.message);
    } finally {
      syncLoading = { ...syncLoading, [target.id]: false };
    }
  }

  async function applySync() {
    if (!syncConfirmTarget) return;
    const target = syncConfirmTarget;
    syncLoading = { ...syncLoading, [target.id]: true };
    try {
      await api.post(`/backup/targets/${target.id}/reconcile?apply=true`, {});
      toast.success(t('backup.syncSuccess'));
      await loadFiles(target.id);
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      syncLoading = { ...syncLoading, [target.id]: false };
      syncConfirmOpen = false;
      syncConfirmTarget = null;
      syncReport = null;
    }
  }

  async function verifiedEntry(targetId, filename) {
    const r = await api.listBackupsOnTarget(targetId);
    const files = [...(r.backups || []), ...(r.config ? [r.config] : [])];
    return files.find((f) => f.filename === filename);
  }

  // The verification is over when the recorded date changes. Comparing it with
  // the clock of the browser hangs as soon as that one runs ahead.
  async function pollVerifyOutcome(targetId, filename, before, onDone) {
    const deadline = Date.now() + 90000; // safety cap for multi-GB archives
    while (!destroyed) {
      if (Date.now() > deadline) {
        onDone({ timeout: true });
        return;
      }
      try {
        const found = await verifiedEntry(targetId, filename);
        if (found && found.last_verified !== before) {
          onDone(
            found.last_verify_error
              ? { error: found.last_verify_error, entry: found }
              : { entry: found }
          );
          return;
        }
      } catch (err) {
        if (err?.status === 404) {
          onDone({ error: err.message });
          return;
        }
        // transient network hiccup; keep polling until the deadline
      }
      await new Promise((res) => setTimeout(res, 1200));
    }
  }

  async function verifyFile(targetId, filename) {
    const key = `${targetId}/${filename}`;
    if (verifying[key]) return;
    verifying = { ...verifying, [key]: true };
    let before;
    let busy = true;
    try {
      before = (await verifiedEntry(targetId, filename))?.last_verified;
      await api.verifyBackup(targetId, filename); // 202 — fires the async job
    } catch (err) {
      busy = false;
      toast.error(err.message);
    }
    if (!busy) {
      verifying = { ...verifying, [key]: false };
      return;
    }
    await pollVerifyOutcome(targetId, filename, before, (res) => {
      verifying = { ...verifying, [key]: false };
      if (res.timeout) {
        toast.error(t('backup.verifyTimeout'));
        return;
      }
      if (res.error) {
        toast.error(t('backup.verifyFailed', { error: res.error }));
        return;
      }
      const e = res.entry;
      verifyResult = {
        name: displayVmName(filename) || filename,
        filename,
        size: e?.size,
        modified: e?.modified,
        sha256: e?.sha256 || '',
        lastVerified: e?.last_verified,
      };
    });
  }

  function copySha() {
    if (!verifyResult?.sha256) return;
    navigator.clipboard.writeText(verifyResult.sha256).then(
      () => toast.success(t('backup.shaCopied')),
      () => toast.error(t('account.copyFailed'))
    );
  }

  function askDeleteFile(targetId, filename) {
    confirmDeleteFile = { targetId, filename };
  }

  async function doDeleteFile() {
    const { targetId, filename } = confirmDeleteFile;
    confirmDeleteFile = null;
    try {
      await api.deleteBackupFile(targetId, filename);
      await loadFiles(targetId);
      toast.success(t('backup.deleted', { name: filename }));
    } catch (err) {
      toast.error(err.message);
    }
  }

  // lastJobFor returns the most recent job for a target, if any.
  function lastJobFor(targetId) {
    const byTarget = jobs.filter((j) => j.target_id === targetId);
    if (byTarget.length === 0) return null;
    byTarget.sort((a, b) => (a.started_at < b.started_at ? 1 : -1));
    return byTarget[0];
  }

  // runSuffixOf extracts the "<ts26>-<randHex>" run identifier from
  // a backup filename (webkvm-<host>-<ts>-<rand>-<name>.tar.zst).
  // Returns null for legacy / unparseable names. The hostname segment
  // must be matched greedily (`.+`, not `[^-]+`): a real hostname can
  // contain hyphens (e.g. "wk-arch"), and a no-hyphen match silently
  // fails for those, pushing every file into "ungrouped" instead of
  // grouping it into its run — same underlying issue as vmNameOf below.
  function runSuffixOf(filename) {
    const m = filename.match(
      /^webkvm-.+-(\d{8}T\d{6}\.\d{9}Z-[0-9a-f]{6,12})-[^/]+\.tar\.(gz|zst)$/
    );
    return m ? m[1] : null;
  }

  // groupFilesByRun groups a target's backup files into runs.
  // Files sharing the same run suffix belong to one backup run.
  // The per-run config tar is split off so it doesn't clutter the
  // VM list (the stable "latest config" snapshot is shown separately
  // via configByTarget; per-run configs stay on disk for compat).
  function groupFilesByRun(files) {
    const byRun = new SvelteMap(); // suffix -> files
    const ungrouped = [];
    for (const f of files) {
      if (f.filename && f.filename.includes('-config.tar.')) continue;
      const s = runSuffixOf(f.filename);
      if (s) {
        if (!byRun.has(s)) byRun.set(s, []);
        byRun.get(s).push(f);
      } else {
        ungrouped.push(f);
      }
    }
    const runs = [];
    for (const [suffix, runFiles] of byRun) {
      const first = runFiles[0];
      runs.push({
        suffix,
        date: first.modified,
        files: runFiles,
        size: runFiles.reduce((acc, f) => acc + (f.size || 0), 0),
      });
    }
    runs.sort((a, b) => (a.date < b.date ? 1 : -1));
    return { runs, ungrouped };
  }

  async function restoreRun(target, suffix) {
    try {
      const res = await api.restoreBackupRun(target.id, suffix);
      if (!res.job_id) throw new Error(res.error || t('backup.restoreFailed'));
      upsertTask({
        id: 'job:' + res.job_id,
        kind: 'restore',
        target_id: target.id,
        title: t('backup.restoreRun'),
        pct: 1,
        stage: 'restore_preparing',
        stage_vars: {},
        message: '',
        status: 'running',
      });
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function deleteRun(target, suffix) {
    askDeleteRun = { targetId: target.id, suffix };
  }

  // --- Incremental backup chain actions -------------------------
  let askRestoreCheckpoint = $state(null); // { target, chain, entry }
  let askDeleteChain = $state(null); // { target, chain }

  function restoreCheckpoint(target, chain, entry) {
    askRestoreCheckpoint = { target, chain, entry };
  }

  async function applyRestoreCheckpoint() {
    if (!askRestoreCheckpoint) return;
    const { target, entry } = askRestoreCheckpoint;
    askRestoreCheckpoint = null;
    try {
      await api.restoreBackup(target.id, { checkpoint: entry.name });
      toast.success(t('backup.chainRestoreTitle'));
      await load();
    } catch (err) {
      toast.error(err.message);
    }
  }

  function deleteChain(target, chain) {
    askDeleteChain = { target, chain };
  }

  async function applyDeleteChain() {
    if (!askDeleteChain) return;
    const { target, chain } = askDeleteChain;
    askDeleteChain = null;
    try {
      await api.deleteBackupChain(target.id, chain.vm_id);
      toast.success(t('backup.chainDeleted'));
      await load();
    } catch {
      toast.error(t('backup.chainDeleteFailed'));
    }
  }

  async function loadChains(targetID) {
    try {
      const res = await api.listBackupChains(targetID);
      chainsByTarget = { ...chainsByTarget, [targetID]: res.chains ?? [] };
    } catch {
      // Chains are best-effort; a failure here doesn't break the page.
    }
  }

  // --- Stable "latest configuration" snapshot actions ------------
  async function verifyConfig(target) {
    const filename = 'config/webkvm-config-latest.tar.zst';
    if (configVerifying[target.id]) return;
    configVerifying = { ...configVerifying, [target.id]: true };
    let before;
    try {
      before = (await verifiedEntry(target.id, filename))?.last_verified;
      await api.verifyBackup(target.id, filename); // 202 — fires the async job
    } catch (err) {
      configVerifying = { ...configVerifying, [target.id]: false };
      toast.error(err.message);
      return;
    }
    await pollVerifyOutcome(target.id, filename, before, (res) => {
      configVerifying = { ...configVerifying, [target.id]: false };
      if (res.timeout) {
        toast.error(t('backup.verifyTimeout'));
        return;
      }
      if (res.error) {
        toast.error(t('backup.verifyFailed', { error: res.error }));
        return;
      }
      const e = res.entry;
      verifyResult = {
        name: 'config',
        filename: e?.filename || filename,
        size: e?.size,
        modified: e?.modified,
        sha256: e?.sha256 || '',
        lastVerified: e?.last_verified,
      };
    });
  }

  async function restoreConfig(target) {
    try {
      const res = await api.restoreBackupConfig(target.id);
      if (!res.job_id) throw new Error(res.error || t('backup.restoreFailed'));
      upsertTask({
        id: 'job:' + res.job_id,
        kind: 'restore',
        target_id: target.id,
        title: t('backup.restoreConfig'),
        pct: 1,
        stage: 'restore_preparing',
        stage_vars: {},
        message: '',
        status: 'running',
      });
    } catch (err) {
      toast.error(err.message);
    }
  }

  function askDeleteConfig(target) {
    askDeleteConfigState = { targetId: target.id };
  }

  async function doDeleteConfig() {
    const { targetId } = askDeleteConfigState;
    askDeleteConfigState = null;
    try {
      await api.deleteBackupConfig(targetId);
      await loadFiles(targetId);
      toast.success(t('backup.configDeleted'));
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function doDeleteRun() {
    const { targetId, suffix } = askDeleteRun;
    askDeleteRun = null;
    try {
      const res = await api.deleteBackupRun(targetId, suffix);
      await loadFiles(targetId);
      toast.success(t('backup.runDeleted', { n: res.removed || 0 }));
    } catch (err) {
      toast.error(err.message);
    }
  }

  // restoreForm is the per-file Restore-as-VM dialog state.
  // - target/filename: which archive
  // - name: what to call the new VM (default = filename stem)
  // - pool: which storage pool to put the disk in (default =
  //   webkvm-disks or the first disk-purpose pool available)
  // - loading: disable the submit button while the API call
  //   is in flight (multi-GB imports can take a while)
  let restoreForm = $state(null);
  let restoreLoading = $state(false);
  let restorePools = $state([]);
  let restoreNetworks = $state([]);

  // Load disk pools + networks once so the dialog's pickers have
  // options without hitting the API every time it opens.
  onMount(async () => {
    // allSettled: if listNetworks fails the operator must still be able
    // to pick a restore pool. With Promise.all, one failed call left
    // BOTH pickers empty and said nothing, so the restore dialog was a
    // dead end with no way to tell "not loaded yet" from "nothing
    // available".
    const [all, nets] = await Promise.allSettled([api.listPools(), api.listNetworks()]);
    if (all.status === 'fulfilled') {
      const pools = all.value || [];
      restorePools = [...vmDiskPools(pools), ...containerPools(pools)];
      if (restorePools.length > 0 && !restoreForm?.pool) {
        const def = restorePools.find((p) => p.name === 'webkvm-disks') || restorePools[0];
        if (restoreForm) restoreForm.pool = def.name;
      }
    } else {
      toast.error(t('backup.restoreDialogLoadFailed'));
    }
    if (nets.status === 'fulfilled') {
      restoreNetworks = nets.value || [];
    }
  });

  // vmNameOf extracts the VM identifier embedded in the archive
  // filename. The runner names per-VM archives with the VM's UUID,
  // so the extracted value is typically a UUID.
  function vmNameOf(filename) {
    // The hostname segment must be matched greedily (`.+`, not `[^-]+`):
    // a real hostname can contain hyphens (e.g. "wk-arch"), and a
    // non-greedy/no-hyphen match silently fails for those, returning
    // null for every VM in the job — which then produces duplicate
    // `null` keys in the Jobs tab's keyed each block below and crashes
    // the whole tab with Svelte's each_key_duplicate error.
    const m = filename.match(/^webkvm-.+-\d{8}T\d{6}\.\d{9}Z-[0-9a-f]{6,12}-(.+)\.tar\.(gz|zst)$/);
    return m ? m[1] : null;
  }

  // displayVmName resolves the archive's VM identifier to a human
  // name when the VM still exists (so a run shows "Ubuntu" instead
  // of a raw UUID). Returns the raw id otherwise.
  function displayVmName(filename) {
    const id = vmNameOf(filename);
    if (!id) return null;
    const known = vms.find((v) => v.id === id);
    return known ? known.name : id;
  }

  // Backup whose files are being browsed: { target, filename }.
  let browsing = $state(null);
  // A PBS row is a whole run; elsewhere the row must be an instance archive.
  const canBrowse = (target, filename) =>
    zimaOS
      ? vms.some((v) => v.type === 'container' && v.id === vmNameOf(filename))
      : target.type === 'pbs' || !!vmNameOf(filename);
  const vmLabel = (id) => vms.find((v) => v.id === id)?.name || id;

  function openRestoreDialog(target, filename) {
    // Derive a sensible default name from the VM inside the archive:
    // <vmname>-restored (e.g. "Ubuntu-restored"). Falls back to a
    // hash-based name for legacy / unparseable archives.
    const vm = displayVmName(filename);
    let defaultName = vm ? `${vm}-restored` : 'restored';
    if (!vm) {
      const base = filename.replace(/\.tar\.(gz|zst)$/, '');
      const m = base.match(/-([0-9a-f-]{36})$/i);
      if (m) defaultName = `restored-${m[1].slice(0, 8)}`;
    }
    const source = vms.find((v) => v.id === vmNameOf(filename));
    const defPool =
      (source?.type === 'container' && containerPools(restorePools)[0]) ||
      restorePools.find((p) => p.name === 'webkvm-disks') ||
      restorePools[0];
    restoreForm = {
      target,
      filename,
      vm,
      choices: [], // instances of a PBS run with more than one
      pick: '',
      name: defaultName,
      pool: defPool?.name || 'webkvm-disks',
      network: '',
      vcpus: '',
      ramMB: '',
      autostart: false,
    };
  }

  function pickRestoreVm(id) {
    const last = restoreForm.pick ? `${vmLabel(restoreForm.pick)}-restored` : 'restored';
    if (restoreForm.name === last) restoreForm.name = `${vmLabel(id)}-restored`;
    restoreForm.pick = id;
  }

  function closeRestoreDialog() {
    if (restoreLoading) return;
    restoreForm = null;
  }

  async function submitRestore() {
    if (!restoreForm || restoreLoading) return;
    if (!restoreForm.name.trim()) {
      toast.error(t('backup.vmNameRequired'));
      return;
    }
    restoreLoading = true;
    try {
      const payload = {
        filename: restoreForm.filename,
        name: restoreForm.name.trim(),
        pool: restoreForm.pool,
      };
      if (restoreForm.pick) payload.vm = restoreForm.pick;
      if (restoreForm.network) payload.network = restoreForm.network;
      if (restoreForm.vcpus) payload.vcpus = Number(restoreForm.vcpus);
      if (restoreForm.ramMB) payload.ram_mb = Number(restoreForm.ramMB);
      if (restoreForm.autostart) payload.autostart = true;
      const r = await api.restoreAsVM(restoreForm.target.id, payload);
      if (!r.job_id) throw new Error(r.error || t('backup.restoreFailed'));
      // The restore runs in the background; keep the dialog open
      // and let pollJobs update the progress bar, then navigate
      // to the new VM when the job completes.
      activeRestore = {
        jobId: r.job_id,
        pct: 1,
        stage: 'restore_preparing',
        stage_vars: {},
        message: '',
      };
      upsertTask({
        id: 'job:' + r.job_id,
        kind: 'restore',
        title: restoreForm.vm || restoreForm.filename,
        pct: 1,
        stage: 'restore_preparing',
        stage_vars: {},
        message: '',
        status: 'running',
      });
      ensureJobsPoller();
    } catch (err) {
      restoreLoading = false;
      if (err.data?.code === 'restore_pick_vm' && restoreForm) {
        restoreForm.choices = err.data.choices;
        pickRestoreVm(err.data.choices[0]);
        return;
      }
      toast.error(err.message || t('backup.restoreFailed'));
    }
  }

  // --- Formatters -----------------------------------------------------
  function fmtBytes(n) {
    if (!n) return '0 B';
    const k = 1024;
    const units = ['B', 'KB', 'MB', 'GB'];
    const i = Math.min(Math.floor(Math.log(n) / Math.log(k)), units.length - 1);
    return `${(n / Math.pow(k, i)).toFixed(1)} ${units[i]}`;
  }

  function fmtDate(iso) {
    if (!iso) return '—';
    return new Date(iso).toLocaleString();
  }

  // vmFilterSummary returns the human description of a target's
  // VM filter. Used both in the card and in the dialog label.
  function vmFilterSummary(target) {
    const filter = target.vm_filter || 'all';
    if (filter === 'groups') {
      const tags = Array.isArray(target.vm_tags) ? target.vm_tags : [];
      if (tags.length === 0) return t('backup.byGroup');
      return `${t('backup.byGroup')}: ${tags.join(', ')}`;
    }
    if (filter === 'all' || !target.vm_ids || target.vm_ids.length === 0) {
      return t('backup.allVms');
    }
    const names = target.vm_ids.map((id) => vms.find((v) => v.id === id)?.name || id).join(', ');
    if (filter === 'include') {
      return t('backup.vmFilterInclude', {
        n: target.vm_ids.length,
        s: target.vm_ids.length === 1 ? '' : 's',
        names,
      });
    }
    return t('backup.vmFilterExclude', { n: target.vm_ids.length, names });
  }

  // --- Tab-change handler --------------------------------------------
  // setTab switches tabs and reloads the per-target archive list when
  // opening Files, so a backup finished while the user was elsewhere
  // shows up without a manual refresh. (Done in a click handler, not
  // a $effect, to avoid Svelte's effect_update_depth_exceeded loop.)
  async function loadSystemBackups() {
    systemBackupsLoading = true;
    try {
      systemBackupsList = await api.systemBackups();
    } catch {
      // Non-fatal: keep last known state
    } finally {
      systemBackupsLoading = false;
    }
  }

  async function doSystemBackup() {
    systemBackupLoading = true;
    try {
      const r = await api.systemBackup();
      showSystemBackupConfirm = false;
      toast.success(
        t('status.backupReady', {
          filename: r.filename,
          size: fmtBytes(r.size),
          duration: (r.duration_ms / 1000).toFixed(1),
        })
      );
      await loadSystemBackups();
    } catch (e) {
      toast.error(e.message || String(e));
    } finally {
      systemBackupLoading = false;
    }
  }

  function setTab(tab) {
    activeTab = tab;
    if (tab === 'files') {
      for (const target of targets) {
        loadFiles(target.id);
      }
    } else if (tab === 'system') {
      void loadSystemBackups();
    }
  }

  // targetName resolves a target id to its display name, so the
  // Jobs tab doesn't show raw ids (or ids of targets that have
  // since been deleted).
  function targetName(id) {
    return targets.find((x) => x.id === id)?.name || id;
  }

  function targetLocation(target) {
    return target?.type === 'pbs' ? target.repository || '' : target?.path || '';
  }

  // jobVms lists the VMs backed up by a job, from the job's non-config
  // archives. Each entry keeps the archive filename as a stable, always
  // unique key alongside the display name — two VMs can share a display
  // name (or, if a filename fails to parse, displayVmName can return
  // null for more than one entry), and keying the Jobs tab's each block
  // by the name itself would then hit Svelte's fatal
  // each_key_duplicate error and blank out the whole tab.
  function jobVms(job) {
    return (job.filenames || [])
      .filter((fn) => !fn.includes('-config'))
      .map((fn) => ({ key: fn, name: displayVmName(fn) }))
      .filter((v) => v.name);
  }
</script>

<div class="p-3 sm:p-5 w-full max-w-[1700px] mx-auto">
  <PageHeader title={t('backup.title')} subtitle={t('backup.subtitle')}>
    {#snippet actions()}
      {#if activeTab === 'targets'}
        <Button onclick={() => (showAddTarget = true)}>
          <Icon name="plus" size={14} class="mr-1.5" />
          {t('backup.addTarget')}
        </Button>
      {:else if activeTab === 'schedules'}
        <Button
          onclick={() => {
            editingSchedule = null;
            showAddSchedule = true;
          }}>{t('backup.addSchedule')}</Button
        >
      {:else if activeTab === 'system' && (!zimaOS || systemBackupsList.mounted)}
        <Button
          onclick={() => (showSystemBackupConfirm = true)}
          disabled={!systemBackupsList.mounted}
          data-testid="backup-now-btn"
        >
          <Icon name="archive" size={14} class="mr-1.5" />
          {t('backup.panelBackupAction')}
        </Button>
      {/if}
    {/snippet}
  </PageHeader>
  {#each jobs.filter((job) => job.error?.includes('thaw guest filesystems:')) as failed (failed.id)}
    <div class="rounded-md border border-destructive p-3 text-destructive break-words" role="alert">
      {backupFailure(failed.error)}
    </div>
  {/each}

  {#if loadError}
    <Alert variant="error" class="mb-4">
      <div class="flex items-center justify-between gap-3 flex-wrap">
        <span>{loadError}</span>
        <Button
          size="sm"
          variant="outline"
          onclick={() => {
            loading = true;
            void load();
          }}
        >
          {t('common.retry')}
        </Button>
      </div>
    </Alert>
  {/if}

  <Alert variant="info" dismissible class="mb-4">
    {t('backup.retentionNotice')}
  </Alert>

  <Card class="p-4 mb-4">
    <div class="flex items-center justify-between gap-3">
      <h2 class="font-medium">{t('backup.lastVerification')}</h2>
      <Button size="sm" variant="outline" onclick={loadVerifyResults} disabled={verifyLoading}>
        {t('backup.verifyRefresh')}
      </Button>
    </div>
    {#if verifyLoading}
      <p class="text-sm text-muted-foreground mt-2">{t('backup.verifyLoading')}</p>
    {:else if verifyError}
      <p class="text-sm text-destructive mt-2" role="alert">
        {t('backup.verifyResultsError')}: {verifyError}
      </p>
    {:else if verifyResults.length === 0}
      <p class="text-sm text-muted-foreground mt-2">{t('backup.verifyEmpty')}</p>
    {:else}
      <ul class="mt-2 space-y-2">
        {#each latestVerifyResults as result (result.vm)}
          <li class="text-sm break-words">
            <span class="font-medium"
              >{vms.find((vm) => vm.id === result.vm)?.name || result.vm}</span
            >
            · {outcomeLabel(result.outcome)}
            {#if result.outcome === 'partial'}<span>({t('backup.verifyPartial')})</span>{/if}
            · {fmtDate(result.ended_at || result.started_at)} · {(
              (result.duration_ms || 0) / 1000
            ).toFixed(1)} s
            {#if result.error || result.cleanup_error}
              <details>
                <summary>{t('backup.verifyErrorDetail')}</summary>
                {#if result.error}<p>{result.error}</p>{/if}
                {#if result.cleanup_error}<p>
                    {t('backup.verifyCleanupError')}: {result.cleanup_error}
                  </p>{/if}
              </details>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </Card>

  <div class="grid grid-cols-2 sm:flex gap-1 mb-4 border-b border-border">
    <button
      class="px-3 py-2 text-sm font-medium border-b-2 transition-colors {activeTab === 'targets'
        ? 'border-accent text-foreground'
        : 'border-transparent text-muted-foreground hover:text-foreground'}"
      onclick={() => setTab('targets')}
    >
      {t('backup.targetsCount', { n: targets.length })}
    </button>
    <button
      class="px-3 py-2 text-sm font-medium border-b-2 transition-colors {activeTab === 'files'
        ? 'border-accent text-foreground'
        : 'border-transparent text-muted-foreground hover:text-foreground'}"
      onclick={() => setTab('files')}
    >
      {t('backup.filesCount')}
    </button>
    <button
      class="px-3 py-2 text-sm font-medium border-b-2 transition-colors {activeTab === 'schedules'
        ? 'border-accent text-foreground'
        : 'border-transparent text-muted-foreground hover:text-foreground'}"
      onclick={() => setTab('schedules')}
    >
      {t('backup.schedulesCount', { n: schedules.length })}
    </button>
    <button
      class="px-3 py-2 text-sm font-medium border-b-2 transition-colors {activeTab === 'jobs'
        ? 'border-accent text-foreground'
        : 'border-transparent text-muted-foreground hover:text-foreground'}"
      onclick={() => setTab('jobs')}
    >
      {t('backup.jobsCount', { n: jobs.length })}
    </button>
    <button
      class="px-3 py-2 text-sm font-medium border-b-2 transition-colors {activeTab === 'system'
        ? 'border-accent text-foreground'
        : 'border-transparent text-muted-foreground hover:text-foreground'}"
      onclick={() => setTab('system')}
    >
      {t('backup.panelConfigTab')}
    </button>
  </div>

  {#if loading}
    <div class="space-y-3" role="presentation" aria-hidden="true">
      {#each Array(3) as _, i (i)}
        <Card class="p-4 space-y-2">
          <Skeleton class="h-4 w-40" />
          <Skeleton class="h-3 w-full" />
          <Skeleton class="h-3 w-2/3" />
        </Card>
      {/each}
    </div>
  {:else if activeTab === 'targets'}
    {#if targets.length === 0 && !loadError}
      <Card class="p-0">
        <EmptyState
          icon="archive"
          title={t('backup.noTargets')}
          description={t('backup.noTargetsYet')}
        >
          {#snippet action()}
            <Button onclick={() => (showAddTarget = true)}>
              <Icon name="plus" size={14} class="mr-1.5" />
              {t('backup.addTarget')}
            </Button>
          {/snippet}
        </EmptyState>
      </Card>
    {:else if targets.length > 0}
      <div class="space-y-3">
        {#each targets as target (target.id)}
          {@const last = lastJobFor(target.id)}
          <Card class="p-4">
            <!-- Wraps on a phone: the name + badges and the three action
               buttons don't fit side by side at ~400px, and the buttons
               used to be squeezed until "Eliminar" read as "E". -->
            <div class="flex flex-wrap items-center justify-between gap-2 mb-2">
              <div class="flex flex-wrap items-center gap-2 min-w-0">
                <span class="font-medium break-all">{target.name}</span>
                <span
                  class="text-[10px] px-1.5 py-0.5 rounded bg-muted text-muted-foreground uppercase"
                  >{target.type}</span
                >
                {#if target.encrypted}
                  <span
                    class="inline-flex items-center gap-1 text-xs px-1.5 py-0.5 rounded border border-border bg-muted text-foreground"
                  >
                    <Icon name="lock" size={10} />
                    {t('backup.encryptedBadge')}
                  </span>
                {/if}
                {#if !target.enabled}
                  <span class="text-[10px] px-1.5 py-0.5 rounded bg-destructive/10 text-destructive"
                    >{t('backup.disabledBadge')}</span
                  >
                {:else if last && last.status === 'success'}
                  <span
                    class="text-[10px] px-1.5 py-0.5 rounded bg-success/10 text-success uppercase"
                    >{t('backup.lastOk')}</span
                  >
                {:else if last && last.status === 'error'}
                  <span
                    class="text-[10px] px-1.5 py-0.5 rounded bg-destructive/10 text-destructive uppercase"
                    >{batchLabel(last) || t('backup.lastFailed')}</span
                  >
                {:else if last && last.status === 'running'}
                  <span
                    class="text-[10px] px-1.5 py-0.5 rounded bg-warning/10 text-warning uppercase"
                    >{t('backup.running')}</span
                  >
                {/if}
              </div>
              <div class="flex flex-wrap gap-1 shrink-0">
                <Button
                  size="xs"
                  onclick={() => runBackup(target)}
                  disabled={runningBackups[target.id] || activeBackup?.targetId === target.id}
                >
                  {activeBackup?.targetId === target.id
                    ? t('backup.running')
                    : t('backup.backupNow')}
                </Button>
                {#if target.retention && (target.retention.keep_last > 0 || target.retention.keep_days > 0 || target.retention.keep_daily > 0 || target.retention.keep_weekly > 0 || target.retention.keep_monthly > 0)}
                  <Button
                    size="xs"
                    variant="outline"
                    onclick={() => pruneTarget(target)}
                    disabled={pruningTargets[target.id]}
                    title={t('backup.pruneTooltip')}
                  >
                    {#if pruningTargets[target.id]}
                      <Spinner size="xs" />
                    {:else}
                      <Icon name="trash" size={12} class="mr-1" />
                      {t('backup.pruneBtn')}
                    {/if}
                  </Button>
                {/if}
                {#if target.id !== 'default'}
                  <Button size="xs" variant="outline" onclick={() => editTarget(target)}
                    >{t('common.edit')}</Button
                  >
                  <Button size="xs" variant="destructive" onclick={() => deleteTarget(target)}>
                    {t('backup.remove')}
                  </Button>
                {/if}
              </div>
            </div>
            {#if activeBackup?.targetId === target.id}
              <ProgressBar
                value={activeBackup.pct}
                label={progressLabel(
                  activeBackup.stage,
                  activeBackup.stage_vars,
                  activeBackup.message || t('backup.running'),
                  t
                )}
                showValue
                size="sm"
                class="mb-2"
              />
            {/if}
            <p class="text-xs text-muted-foreground font-mono mb-2">{targetLocation(target)}</p>
            <div class="flex items-center justify-between gap-2">
              <p class="text-xs text-muted-foreground">
                <span class="font-medium text-foreground/70">{t('backup.backsUp')}</span>
                {vmFilterSummary(target)}
              </p>
              {#if last}
                <span class="text-xs text-muted-foreground tnum shrink-0">
                  {t('backup.lastRun', { date: fmtDate(last.started_at) })}
                </span>
              {:else}
                <span class="text-xs text-muted-foreground shrink-0">{t('backup.neverRun')}</span>
              {/if}
            </div>
            <!-- Incremental backup chains -->
            {@const chains = chainsByTarget[target.id] ?? []}
            {#if chains.length > 0}
              <div class="mt-3 pt-3 border-t">
                <div class="flex items-center justify-between mb-2">
                  <span class="text-xs font-medium text-muted-foreground">{t('backup.chains')}</span
                  >
                </div>
                <div class="space-y-2">
                  {#each chains as chain (chain.vm_id)}
                    <div class="text-xs">
                      <div class="flex items-center gap-2 mb-1">
                        <span class="font-medium">{chain.vm_name || chain.vm_id}</span>
                        <span class="text-muted-foreground">
                          {chain.entries.length}
                          {t('backup.chainCheckpoints')}
                        </span>
                      </div>
                      <div class="flex flex-wrap gap-1">
                        {#each chain.entries as entry, idx (entry.name)}
                          <span
                            class="inline-flex items-center gap-1 text-[10px] px-1.5 py-0.5 rounded-full {idx ===
                            0
                              ? 'bg-success/10 text-success'
                              : 'bg-accent/10 text-accent'} font-mono"
                          >
                            {idx === 0 ? t('backup.chainBase') : t('backup.chainIncremental')}
                            {entry.name}
                          </span>
                        {/each}
                      </div>
                      <div class="flex flex-wrap gap-1 mt-1.5">
                        {#each chain.entries as entry, idx (entry.name)}
                          <Button
                            size="xs"
                            variant="outline"
                            onclick={() => restoreCheckpoint(target, chain, entry)}
                            title="{t('backup.chainRestore')} {entry.name}"
                          >
                            {t('backup.chainRestore')} #{idx + 1}
                          </Button>
                        {/each}
                        <Button
                          size="xs"
                          variant="destructive"
                          onclick={() => deleteChain(target, chain)}
                        >
                          {t('backup.chainDelete')}
                        </Button>
                      </div>
                    </div>
                  {/each}
                </div>
              </div>
            {/if}
          </Card>
        {/each}
      </div>
    {/if}
  {:else if activeTab === 'files'}
    {#if targets.length === 0 && !loadError}
      <EmptyState compact icon="archive" title={t('backup.noTargetsYet')} />
    {:else if targets.length > 0}
      <div class="space-y-4">
        {#each targets as target (target.id)}
          {@const files = filesByTarget[target.id]}
          <Card class="p-4">
            <div class="flex items-center justify-between mb-3">
              <div>
                <div class="font-medium">{target.name}</div>
                <p class="text-xs text-muted-foreground font-mono">{targetLocation(target)}</p>
              </div>
              <div class="flex gap-1.5">
                <Button
                  size="xs"
                  variant="outline"
                  onclick={() => triggerSync(target)}
                  disabled={syncLoading[target.id]}
                >
                  {syncLoading[target.id] ? t('backup.syncing') : t('backup.sync')}
                </Button>
                <Button
                  size="xs"
                  variant="outline"
                  onclick={() => loadFiles(target.id)}
                  disabled={filesLoading[target.id]}
                >
                  {filesLoading[target.id] ? t('backup.refreshing') : t('backup.refresh')}
                </Button>
              </div>
            </div>

            {#if target.type === 'pbs'}
              <p class="text-xs text-muted-foreground mb-2">{t('backup.pbsVerifyDisabled')}</p>
            {/if}

            <!-- Stable "latest configuration" snapshot -->
            <div class="border border-border rounded-md bg-background overflow-hidden mb-3">
              <div class="flex flex-wrap items-center justify-between gap-2 px-3 py-2 bg-muted/40">
                <div class="min-w-0">
                  <div class="text-sm font-medium flex items-center gap-2">
                    <svg
                      class="w-3.5 h-3.5 text-muted-foreground shrink-0"
                      fill="none"
                      stroke="currentColor"
                      stroke-width="2"
                      viewBox="0 0 24 24"
                      aria-hidden="true"
                      ><path
                        d="M12 15v2m-6 4h12a2 2 0 0 0 2-2v-6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2zm10-10V7a4 4 0 0 0-8 0v4h8z"
                      /></svg
                    >
                    {t('backup.configSection')}
                  </div>
                  {#if configByTarget[target.id]}
                    <div class="text-xs text-muted-foreground">
                      {fmtDate(configByTarget[target.id].modified)} · {fmtBytes(
                        configByTarget[target.id].size
                      )}
                    </div>
                  {/if}
                </div>
                {#if configByTarget[target.id]}
                  <div class="flex gap-1 shrink-0">
                    <Button
                      size="xs"
                      variant="outline"
                      onclick={() => verifyConfig(target)}
                      disabled={target.type === 'pbs' || configVerifying[target.id]}
                      title={target.type === 'pbs' ? t('backup.pbsVerifyDisabled') : undefined}
                    >
                      {configVerifying[target.id] ? '…' : t('backup.verify')}
                    </Button>
                    <Button
                      size="xs"
                      variant="outline"
                      onclick={() => restoreConfig(target)}
                      disabled={restoreTasks.some((x) => x.target_id === target.id)}
                      >{restoreTasks.some((x) => x.target_id === target.id)
                        ? t('backup.restoring')
                        : t('backup.restoreConfig')}</Button
                    >
                    <Button size="xs" variant="destructive" onclick={() => askDeleteConfig(target)}
                      >{t('backup.delete')}</Button
                    >
                  </div>
                {:else if !filesLoading[target.id]}
                  <span class="text-xs text-muted-foreground">{t('backup.configEmpty')}</span>
                {/if}
              </div>
              {#if configByTarget[target.id]}
                <div class="px-3 py-1.5 text-xs text-muted-foreground border-t border-border">
                  {t('backup.configHint')}
                </div>
              {/if}
            </div>

            {#if filesLoading[target.id] && !files}
              <p class="text-sm text-muted-foreground">{t('common.loading')}</p>
            {:else if !files || files.length === 0}
              <EmptyState compact icon="archive" title={t('backup.noBackupFilesYet')} />
            {:else}
              {@const { runs, ungrouped } = groupFilesByRun(files)}
              <div class="space-y-3">
                {#each runs as run (run.suffix)}
                  <div class="border border-border rounded-md bg-background">
                    <div
                      class="flex flex-wrap items-center justify-between gap-2 px-3 py-2 bg-muted/40 rounded-t-md"
                    >
                      <div class="min-w-0">
                        <div class="text-sm font-medium">
                          {t('backup.runLabel', { date: fmtDate(run.date) })}
                        </div>
                        <div class="text-xs text-muted-foreground">
                          {t('backup.runFiles', {
                            n: run.files.length,
                            // The key is '{n} file{s} · {size}'. Without
                            // `s` the literal placeholder was rendered
                            // to the user as "3 file{s} · 1.2 GB" in all
                            // three locales.
                            s: run.files.length === 1 ? '' : 's',
                            size: fmtBytes(run.size),
                          })}
                        </div>
                      </div>
                      <div class="flex gap-1 shrink-0">
                        <Button
                          size="xs"
                          variant="outline"
                          onclick={() => restoreRun(target, run.suffix)}
                          disabled={restoreTasks.some((x) => x.target_id === target.id)}
                          >{restoreTasks.some((x) => x.target_id === target.id)
                            ? t('backup.restoring')
                            : t('backup.restoreRun')}</Button
                        >
                        <Button
                          size="xs"
                          variant="destructive"
                          onclick={() => deleteRun(target, run.suffix)}
                          >{t('backup.deleteRun')}</Button
                        >
                      </div>
                    </div>
                    <div class="space-y-1.5 p-2">
                      {#each run.files as f (f.filename)}
                        <div
                          class="flex flex-wrap items-center justify-between gap-2 py-1.5 px-2 rounded bg-muted/30"
                        >
                          <div class="min-w-0 flex-1 basis-40">
                            {#if displayVmName(f.filename)}
                              <div class="text-sm font-medium truncate">
                                {displayVmName(f.filename)}
                              </div>
                              <div class="font-mono text-xs text-muted-foreground truncate">
                                {f.filename}
                              </div>
                            {:else}
                              <div class="font-mono text-sm truncate">{f.filename}</div>
                            {/if}
                            <div class="text-xs text-muted-foreground">
                              {fmtBytes(f.size)} · {fmtDate(f.modified)}
                            </div>
                          </div>
                          <div class="flex gap-1 shrink-0">
                            <Button
                              size="xs"
                              variant="outline"
                              onclick={() => verifyFile(target.id, f.filename)}
                              disabled={target.type === 'pbs' ||
                                verifying[`${target.id}/${f.filename}`]}
                              title={target.type === 'pbs'
                                ? t('backup.pbsVerifyDisabled')
                                : undefined}
                            >
                              {verifying[`${target.id}/${f.filename}`] ? '…' : t('backup.verify')}
                            </Button>
                            {#if canBrowse(target, f.filename)}
                              <Button
                                size="xs"
                                variant="outline"
                                onclick={() => (browsing = { target, filename: f.filename })}
                              >
                                {t('backup.browse.action')}
                              </Button>
                            {/if}
                            <Button
                              size="xs"
                              variant="outline"
                              onclick={() => openRestoreDialog(target, f.filename)}
                            >
                              {t('backup.restore')}
                            </Button>
                            <Button
                              size="xs"
                              variant="outline"
                              onclick={() => askDeleteFile(target.id, f.filename)}
                            >
                              {t('backup.delete')}
                            </Button>
                          </div>
                        </div>
                      {/each}
                    </div>
                  </div>
                {/each}
                {#if ungrouped.length > 0}
                  <div class="space-y-1.5">
                    {#each ungrouped as f (f.filename)}
                      <div
                        class="flex flex-wrap items-center justify-between gap-2 py-1.5 px-2 rounded bg-muted/30"
                      >
                        <div class="min-w-0 flex-1 basis-40">
                          {#if displayVmName(f.filename)}
                            <div class="text-sm font-medium truncate">
                              {displayVmName(f.filename)}
                            </div>
                            <div class="font-mono text-xs text-muted-foreground truncate">
                              {f.filename}
                            </div>
                          {:else}
                            <div class="font-mono text-sm truncate">{f.filename}</div>
                          {/if}
                          <div class="text-xs text-muted-foreground">
                            {fmtBytes(f.size)} · {fmtDate(f.modified)}
                          </div>
                        </div>
                        <div class="flex gap-1 shrink-0">
                          <Button
                            size="xs"
                            variant="outline"
                            onclick={() => verifyFile(target.id, f.filename)}
                            disabled={target.type === 'pbs' ||
                              verifying[`${target.id}/${f.filename}`]}
                            title={target.type === 'pbs'
                              ? t('backup.pbsVerifyDisabled')
                              : undefined}
                          >
                            {verifying[`${target.id}/${f.filename}`] ? '…' : t('backup.verify')}
                          </Button>
                          {#if canBrowse(target, f.filename)}
                            <Button
                              size="xs"
                              variant="outline"
                              onclick={() => (browsing = { target, filename: f.filename })}
                            >
                              {t('backup.browse.action')}
                            </Button>
                          {/if}
                          <Button
                            size="xs"
                            variant="outline"
                            onclick={() => openRestoreDialog(target, f.filename)}
                          >
                            {t('backup.restore')}
                          </Button>
                          <Button
                            size="xs"
                            variant="outline"
                            onclick={() => askDeleteFile(target.id, f.filename)}
                          >
                            {t('backup.delete')}
                          </Button>
                        </div>
                      </div>
                    {/each}
                  </div>
                {/if}
              </div>
            {/if}
          </Card>
        {/each}
      </div>
    {/if}
  {:else if activeTab === 'schedules'}
    {#if schedules.length === 0 && !loadError}
      <EmptyState compact icon="clock" title={t('backup.noSchedules')} />
    {:else if schedules.length > 0}
      <div class="space-y-3">
        {#each schedules as s (s.id)}
          <Card class="p-4 flex-row items-center justify-between">
            <div>
              <div class="flex items-center gap-2">
                <span class="font-medium">{s.name}</span>
                {#if s.mode}
                  <span
                    class="inline-flex items-center text-[10px] px-1.5 py-0.5 rounded-full {s.mode ===
                    'incremental'
                      ? 'bg-accent/10 text-accent'
                      : 'bg-muted text-muted-foreground'} font-medium"
                  >
                    {s.mode === 'incremental'
                      ? t('backup.jobModeIncremental')
                      : t('backup.jobModeFull')}
                  </span>
                {/if}
                {#if !s.enabled}
                  <span class="text-[10px] px-1.5 py-0.5 rounded bg-muted text-muted-foreground"
                    >{t('backup.disabledBadge')}</span
                  >
                {/if}
                {#if s.last_status === 'success'}
                  <span class="text-[10px] px-1.5 py-0.5 rounded bg-success/10 text-success"
                    >{t('backup.lastOk')}</span
                  >
                {:else if s.last_status === 'error'}
                  <span class="text-[10px] px-1.5 py-0.5 rounded bg-destructive/10 text-destructive"
                    >{t('backup.lastFailed')}</span
                  >
                {/if}
              </div>
              <p class="text-xs text-muted-foreground mt-1">
                <span class="font-mono">{s.cron}</span> · {t('backup.target')}
                <span class="font-mono">{s.target_id}</span> · {t('backup.lastRun', {
                  date: fmtDate(s.last_run_at),
                })}
              </p>
              {#if s.last_error}
                <p class="text-xs text-destructive mt-1">{s.last_error}</p>
              {/if}
            </div>
            <div class="flex gap-1">
              <Button
                size="xs"
                variant="outline"
                onclick={() => {
                  editingSchedule = s;
                  showAddSchedule = true;
                }}
              >
                {t('backup.editSchedule')}
              </Button>
              <Button size="xs" variant="outline" onclick={() => toggleSchedule(s)}>
                {s.enabled ? t('backup.disable') : t('backup.enable')}
              </Button>
              <Button size="xs" variant="destructive" onclick={() => deleteSchedule(s)}
                >{t('backup.remove')}</Button
              >
            </div>
          </Card>
        {/each}
      </div>
    {/if}
  {:else if activeTab === 'jobs'}
    {#if jobs.length === 0 && !loadError}
      <EmptyState compact icon="archive" title={t('backup.noJobs')} />
    {:else if jobs.length > 0}
      <div class="space-y-1">
        {#each jobs as j (j.id)}
          <Card class="p-3 flex-row items-center justify-between text-sm">
            <div class="flex items-center gap-3">
              <span
                class="w-2 h-2 rounded-full {j.status === 'success'
                  ? 'bg-success'
                  : j.status === 'error'
                    ? 'bg-destructive'
                    : 'bg-warning'}"
              ></span>
              <div>
                <div class="font-medium flex items-center gap-2">
                  {j.schedule_id
                    ? t('backup.schedulePrefix', { id: j.schedule_id })
                    : t('backup.manual')}
                  · {t('backup.targetPrefix', { id: targetName(j.target_id) })}
                  {#if j.mode}
                    <span
                      class="inline-flex items-center text-[10px] px-1.5 py-0.5 rounded-full {j.mode ===
                      'incremental'
                        ? 'bg-accent/10 text-accent'
                        : 'bg-muted text-muted-foreground'} font-medium"
                    >
                      {j.mode === 'incremental'
                        ? t('backup.jobModeIncremental')
                        : t('backup.jobModeFull')}
                    </span>
                  {/if}
                  {#if j.checkpoint_id}
                    <span
                      class="inline-flex items-center text-[10px] px-1.5 py-0.5 rounded-full bg-accent/10 text-accent font-mono"
                    >
                      {j.checkpoint_id}
                    </span>
                  {/if}
                  {#if j.notes?.some((n) => n.code === 'incremental_unavailable_fallback_full')}
                    <span
                      class="inline-flex items-center text-[10px] px-1.5 py-0.5 rounded-full bg-warning/10 text-warning font-medium"
                    >
                      {t('backup.incrementalFallbackFull')}
                    </span>
                  {/if}
                </div>
                <div class="text-xs text-muted-foreground">
                  {fmtDate(j.started_at)}{j.ended_at ? ` → ${fmtDate(j.ended_at)}` : ''}
                  · {fmtBytes(j.size)}
                </div>
                {#if jobVms(j).length > 0}
                  <div class="flex flex-wrap gap-1 mt-1.5">
                    {#each jobVms(j) as vm (vm.key)}
                      <span
                        class="inline-flex items-center gap-1 text-[10px] px-1.5 py-0.5 rounded-full bg-accent/10 text-accent font-medium"
                      >
                        <svg
                          class="w-2.5 h-2.5"
                          fill="none"
                          stroke="currentColor"
                          stroke-width="2"
                          viewBox="0 0 24 24"
                          aria-hidden="true"
                          ><rect x="2" y="3" width="20" height="14" rx="2" /><line
                            x1="8"
                            y1="21"
                            x2="16"
                            y2="21"
                          /><line x1="12" y1="17" x2="12" y2="21" /></svg
                        >
                        {vm.name}
                      </span>
                    {/each}
                  </div>
                {/if}
                {#each j.notes ?? [] as note (note.code + note.vm_id + note.detail)}
                  {#if noteText(note)}
                    <div class="text-xs text-warning mt-1">{noteText(note)}</div>
                  {/if}
                {/each}
                {#if batchLabel(j)}
                  <div class="text-xs text-warning">{batchLabel(j)}</div>
                {/if}
                {#if j.error}
                  <div class="text-xs text-destructive mt-1">{backupFailure(j.error)}</div>
                {/if}
              </div>
            </div>
          </Card>
        {/each}
      </div>
    {/if}
  {:else if activeTab === 'system'}
    <Card class="p-5 space-y-4">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="max-w-2xl">
          <h2 class="text-sm font-semibold">{t('backup.panelBackupTitle')}</h2>
          <p class="text-xs text-muted-foreground mt-1 leading-relaxed">
            {t('backup.panelBackupDesc')}
          </p>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <Button
            variant="outline"
            size="sm"
            onclick={loadSystemBackups}
            disabled={systemBackupsLoading}
          >
            <Icon name="refresh" size={14} class="mr-1.5" />
            {systemBackupsLoading ? t('common.loading') : t('status.refresh')}
          </Button>
          {#if !zimaOS || systemBackupsList.mounted}<Button
              size="sm"
              onclick={() => (showSystemBackupConfirm = true)}
              disabled={!systemBackupsList.mounted}
            >
              <Icon name="archive" size={14} class="mr-1.5" />
              {t('backup.panelBackupAction')}
            </Button>{/if}
        </div>
      </div>

      {#if !systemBackupsList.mounted}
        <Alert variant="info">{t('backup.panelBackupUnmounted')}</Alert>
      {:else if !systemBackupsList.backups || systemBackupsList.backups.length === 0}
        <p class="text-sm text-muted-foreground">
          {t('backup.panelBackupEmpty', { host: systemBackupsList.host })}
        </p>
      {:else}
        <div class="divide-y divide-border/60 rounded-xl border border-border/70">
          {#each systemBackupsList.backups as b (b.filename || b)}
            <div class="flex justify-between gap-2 items-baseline px-3.5 py-2.5 text-sm">
              <span class="font-mono text-xs truncate" title={b.filename}>{b.filename}</span>
              <span class="text-muted-foreground text-xs tnum shrink-0">
                {fmtBytes(b.size)} · {fmtDate(b.modified)}
              </span>
            </div>
          {/each}
        </div>
      {/if}
    </Card>
  {/if}
</div>

<ConfirmDialog
  bind:open={showSystemBackupConfirm}
  title={t('backup.panelBackupTitle')}
  description={t('backup.panelBackupDesc')}
  confirmLabel={t('backup.panelBackupAction')}
  variant="default"
  loading={systemBackupLoading}
  onConfirm={doSystemBackup}
/>

<ConfirmDialog
  open={showAddTarget}
  title={editingTarget ? t('backup.editTargetTitle') : t('backup.addTargetTitle')}
  message={editingTarget ? t('backup.editTargetMsg') : t('backup.addTargetMsg')}
  confirmLabel={editingTarget ? t('common.save') : t('backup.addTarget')}
  onConfirm={addTarget}
  onCancel={resetAddTarget}
>
  <div class="space-y-3">
    <div>
      <label class="text-sm font-medium block mb-1" for="add-tgt-name">{t('backup.name')}</label>
      <Input id="add-tgt-name" bind:value={newTargetName} placeholder="copias-nas" />
    </div>
    <div>
      <label class="text-sm font-medium block mb-1" for="add-tgt-type">{t('backup.type')}</label>
      <select
        id="add-tgt-type"
        value={newTargetType}
        onchange={(e) => {
          newTargetType = e.currentTarget.value;
          testResult = null;
        }}
        class="w-full h-8 rounded-lg border border-border bg-background px-2 text-sm"
      >
        <option value="local">{t('backup.localDir')}</option>
        <option value="nfs">{t('backup.nfsMounted')}</option>
        <option value="smb">{t('backup.smbMounted')}</option>
        <option value="sftp">{t('backup.sftpType')}</option>
        <option value="s3">{t('backup.s3Type')}</option>
        <option value="pbs">{t('backup.pbsType')}</option>
      </select>
    </div>
    {#if newTargetType === 'sftp'}
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-host">{t('backup.host')}</label
          >
          <Input id="add-tgt-host" bind:value={newTargetHost} placeholder="backup.example.com" />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-port">{t('backup.port')}</label
          >
          <Input id="add-tgt-port" type="number" bind:value={newTargetPort} min="1" max="65535" />
        </div>
      </div>
      <div>
        <label class="text-sm font-medium block mb-1" for="add-tgt-user"
          >{t('backup.username')}</label
        >
        <Input id="add-tgt-user" bind:value={newTargetUsername} placeholder="backup" />
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pass"
            >{t('backup.password')}</label
          >
          <Input
            id="add-tgt-pass"
            bind:value={newTargetPassword}
            type="password"
            placeholder={editingTarget ? '••••••••' : ''}
            autocomplete="new-password"
          />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-key"
            >{t('backup.sshKeyPath')}</label
          >
          <Input
            id="add-tgt-key"
            bind:value={newTargetSSHKeyPath}
            placeholder="/root/.ssh/id_ed25519"
          />
        </div>
      </div>
      <p class="text-xs text-muted-foreground">{t('backup.sftpHint')}</p>
      <div>
        <label class="text-sm font-medium block mb-1" for="add-tgt-known-hosts"
          >{t('backup.knownHosts')}</label
        >
        <textarea
          id="add-tgt-known-hosts"
          bind:value={newTargetKnownHosts}
          rows="2"
          placeholder="ssh-ed25519 SHA256:ABC123…"
          class="w-full rounded-lg border border-border bg-background px-2 py-1.5 text-sm font-mono placeholder:opacity-60"
        ></textarea>
        <p class="text-xs text-muted-foreground mt-1">
          {t('backup.knownHostsHint')}
          {#if !editingTarget}
            {t('backup.knownHostsTestHint')}
          {/if}
        </p>
      </div>
    {/if}
    {#if newTargetType === 'nfs' || newTargetType === 'smb'}
      <p class="text-xs text-muted-foreground">{t('backup.netfsHint')}</p>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-net-host"
            >{t('backup.host')}
            <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
          >
          <Input id="add-tgt-net-host" bind:value={newTargetHost} placeholder="192.0.2.2" />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-net-dir">
            {newTargetType === 'nfs' ? t('backup.exportPath') : t('backup.shareName')}
          </label>
          <Input
            id="add-tgt-net-dir"
            bind:value={newTargetSourceDir}
            placeholder={newTargetType === 'nfs' ? '/export/backups' : 'backups'}
          />
        </div>
      </div>
      <RemoteFolderBrowser
        format={newTargetType === 'nfs' ? 'nfs' : 'cifs'}
        host={newTargetHost}
        sourceDir={newTargetSourceDir}
        username={newTargetUsername}
        password={newTargetPassword}
        onSelect={(sub) => (newTargetSourceDir = joinPath(newTargetSourceDir, sub))}
      />
      {#if newTargetType === 'smb'}
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label class="text-sm font-medium block mb-1" for="add-tgt-net-user"
              >{t('backup.username')}
              <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
            >
            <Input id="add-tgt-net-user" bind:value={newTargetUsername} autocomplete="off" />
          </div>
          <div>
            <label class="text-sm font-medium block mb-1" for="add-tgt-net-pass"
              >{t('backup.password')}</label
            >
            <Input
              id="add-tgt-net-pass"
              bind:value={newTargetPassword}
              type="password"
              placeholder={editingTarget ? '••••••••' : ''}
              autocomplete="new-password"
            />
          </div>
        </div>
      {/if}
    {/if}
    {#if newTargetType === 's3'}
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-endpoint"
            >{t('backup.endpoint')}</label
          >
          <Input
            id="add-tgt-endpoint"
            bind:value={newTargetEndpoint}
            placeholder="https://s3.us-east-1.amazonaws.com"
          />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-region"
            >{t('backup.region')}</label
          >
          <Input id="add-tgt-region" bind:value={newTargetRegion} placeholder="us-east-1" />
        </div>
      </div>
      <div>
        <label class="text-sm font-medium block mb-1" for="add-tgt-bucket"
          >{t('backup.bucket')}</label
        >
        <Input id="add-tgt-bucket" bind:value={newTargetBucket} placeholder="webkvm-backups" />
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-ak"
            >{t('backup.accessKey')}</label
          >
          <Input
            id="add-tgt-ak"
            bind:value={newTargetAccessKey}
            autocomplete="off"
            placeholder={editingTarget ? '••••••••' : ''}
          />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-sk"
            >{t('backup.secretKey')}</label
          >
          <Input
            id="add-tgt-sk"
            bind:value={newTargetSecretKey}
            type="password"
            autocomplete="new-password"
            placeholder={editingTarget ? '••••••••' : ''}
          />
        </div>
      </div>
      <p class="text-xs text-muted-foreground">{t('backup.s3Hint')}</p>
    {/if}
    {#if newTargetType === 'pbs'}
      <div>
        <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-repo"
          >{t('backup.pbsRepository')}</label
        >
        <Input
          id="add-tgt-pbs-repo"
          bind:value={newTargetRepository}
          placeholder="user@pbs!token@pbs.example.com:datastore"
          class="font-mono"
        />
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-ns"
            >{t('backup.pbsNamespace')}
            <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
          >
          <Input id="add-tgt-pbs-ns" bind:value={newTargetNamespace} placeholder="prod/vms" />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-backup-id"
            >{t('backup.pbsBackupId')}
            <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
          >
          <Input id="add-tgt-pbs-backup-id" bind:value={newTargetBackupID} placeholder="webkvm" />
        </div>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-auth-id"
            >{t('backup.pbsAuthId')}
            <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
          >
          <Input
            id="add-tgt-pbs-auth-id"
            bind:value={newTargetAuthID}
            placeholder="user@pbs!token"
          />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-fp"
            >{t('backup.pbsFingerprint')}
            <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
          >
          <Input
            id="add-tgt-pbs-fp"
            bind:value={newTargetFingerprint}
            placeholder="aa:bb:cc:..."
            class="font-mono"
          />
        </div>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-pass"
            >{t('backup.password')}</label
          >
          <Input
            id="add-tgt-pbs-pass"
            bind:value={newTargetPassword}
            type="password"
            placeholder={editingTarget ? '••••••••' : ''}
            autocomplete="new-password"
          />
        </div>
        <div>
          <label class="text-sm font-medium block mb-1" for="add-tgt-pbs-enc-key"
            >{t('backup.pbsEncryptionKey')}
            <span class="font-normal text-muted-foreground">({t('backup.optional')})</span></label
          >
          <Input
            id="add-tgt-pbs-enc-key"
            bind:value={newTargetEncryptionKey}
            type="password"
            placeholder={editingTarget ? '••••••••' : ''}
            autocomplete="new-password"
          />
        </div>
      </div>
      <p class="text-xs text-muted-foreground">{t('backup.pbsHint')}</p>
    {/if}
    {#if newTargetType !== 'pbs'}
      <div>
        <label class="text-sm font-medium block mb-1" for="add-tgt-path">
          {newTargetType === 'sftp'
            ? t('backup.remoteDir')
            : newTargetType === 's3'
              ? t('backup.s3Prefix')
              : t('backup.path')}
          {#if editingTarget && editingTarget.id === 'default'}
            <span class="text-xs text-muted-foreground font-normal"
              >{t('backup.pinnedByBackend')}</span
            >
          {/if}
        </label>
        <Input
          id="add-tgt-path"
          bind:value={newTargetPath}
          placeholder={newTargetType === 'sftp'
            ? '/backups/webkvm'
            : newTargetType === 's3'
              ? 'optional-prefix'
              : '/mnt/backups'}
          class="font-mono"
          disabled={!!(editingTarget && editingTarget.id === 'default')}
        />
      </div>
      <div class="space-y-2" data-testid="target-encryption">
        <label class="flex items-center gap-2 text-sm cursor-pointer">
          <input type="checkbox" bind:checked={newTargetEncrypt} class="accent-accent" />
          {t('backup.encryptArchives')}
        </label>
        {#if newTargetEncrypt}
          <Input
            id="add-tgt-passphrase"
            bind:value={newTargetEncryptionKey}
            type="password"
            aria-label={t('backup.encryptionPassphrase')}
            placeholder={editingTarget?.encrypted ? '••••••••' : t('backup.encryptionPassphrase')}
            autocomplete="new-password"
          />
          <p class="text-xs text-warning">{t('backup.encryptionWarning')}</p>
          {#if newTargetType === 'local'}
            <p class="text-xs text-muted-foreground">{t('backup.encryptionNoIncremental')}</p>
          {/if}
        {:else if editingTarget?.encrypted}
          <p class="text-xs text-muted-foreground">{t('backup.encryptionOffHint')}</p>
        {/if}
      </div>
    {/if}
    <div class="flex items-center gap-2">
      <Button size="sm" variant="outline" onclick={testTarget} disabled={testing}>
        {testing ? t('backup.testing') : t('backup.test')}
      </Button>
      {#if testResult}
        <span
          class="text-xs inline-flex items-center gap-1 {testResult.ok
            ? 'text-success'
            : 'text-destructive'}"
        >
          <Icon name={testResult.ok ? 'check' : 'x'} size={12} />
          <span>{testResult.ok ? t('backup.testOk') : testResult.message}</span>
        </span>
      {/if}
    </div>

    <!--
      VM selector: three radios, plus a conditional checkbox list
      with a search box. The list is bound to newTargetVMIDs as a
      Set-like array; toggling a checkbox adds or removes its VM ID.

      The checkboxes are native <input type=checkbox> rather than
      the bespoke Checkbox.svelte wrapper because that component
      only exposes bind:checked — it has no `onchange` prop, so
      imperative mutations on newTargetVMIDs wouldn't propagate.
    -->
    <div>
      <div class="text-sm font-medium mb-1">{t('backup.vmsLabel')}</div>
      <div class="flex flex-wrap gap-3 mb-2">
        <label class="flex items-center gap-1.5 text-sm cursor-pointer">
          <input
            type="radio"
            name="vm-filter"
            value="all"
            checked={newTargetVMFilter === 'all'}
            onchange={() => {
              newTargetVMFilter = 'all';
              newTargetVMIDs = [];
            }}
            class="accent-accent"
          />
          {t('backup.allVms')}
        </label>
        <label class="flex items-center gap-1.5 text-sm cursor-pointer">
          <input
            type="radio"
            name="vm-filter"
            value="include"
            checked={newTargetVMFilter === 'include'}
            onchange={() => (newTargetVMFilter = 'include')}
            class="accent-accent"
          />
          {t('backup.selectedOnly')}
        </label>
        <label class="flex items-center gap-1.5 text-sm cursor-pointer">
          <input
            type="radio"
            name="vm-filter"
            value="exclude"
            checked={newTargetVMFilter === 'exclude'}
            onchange={() => (newTargetVMFilter = 'exclude')}
            class="accent-accent"
          />
          {t('backup.allExcept')}
        </label>
        <label class="flex items-center gap-1.5 text-sm cursor-pointer">
          <input
            type="radio"
            name="vm-filter"
            value="groups"
            checked={newTargetVMFilter === 'groups'}
            onchange={() => (newTargetVMFilter = 'groups')}
            class="accent-accent"
          />
          {t('backup.byGroup')}
        </label>
      </div>
      {#if newTargetVMFilter === 'groups'}
        <!-- Backup-by-group policy selector with selectable chips. -->
        {#if allGroups.length === 0}
          <div class="border border-dashed border-border rounded-lg my-2 bg-muted/20">
            <EmptyState compact icon="layers" title={t('vms.noGroups')} />
          </div>
        {:else}
          <div
            class="flex flex-wrap gap-1.5 my-2 p-3 border border-border rounded-lg bg-background/50 max-h-48 overflow-y-auto"
          >
            {#each allGroups as g (g.name)}
              {@const active = newTargetVMGroups.includes(g.name)}
              <button
                type="button"
                onclick={() => {
                  if (active) {
                    newTargetVMGroups = newTargetVMGroups.filter((x) => x !== g.name);
                  } else {
                    newTargetVMGroups = [...newTargetVMGroups, g.name];
                  }
                }}
                class="text-xs px-3 py-1.5 rounded-full border transition cursor-pointer font-medium select-none {active
                  ? 'border-transparent text-white shadow-sm ring-1 ring-white/20'
                  : 'hover:bg-muted/60 opacity-85 hover:opacity-100'}"
                style={active
                  ? `background-color: ${g.color}`
                  : `border-color: ${g.color}50; color: ${g.color}; background-color: ${g.color}15`}
              >
                {g.name}
              </button>
            {/each}
          </div>
        {/if}
        <p class="text-xs text-muted-foreground">
          {t('backup.groupsHint', {
            n: newTargetVMGroups.length,
            s: newTargetVMGroups.length === 1 ? '' : 's',
          })}
        </p>
      {:else if newTargetVMFilter !== 'all'}
        <Input bind:value={vmSearch} placeholder={t('backup.searchVms')} class="mb-2" />
        <div
          class="border border-border rounded-md bg-background max-h-48 overflow-y-auto p-1 space-y-0.5"
        >
          {#each goneTargetVMIDs as id (id)}
            <label
              class="flex items-start gap-2 px-2 py-1.5 rounded cursor-pointer hover:bg-muted/40"
            >
              <input
                type="checkbox"
                checked
                onchange={() => (newTargetVMIDs = newTargetVMIDs.filter((x) => x !== id))}
                class="mt-0.5 h-4 w-4 rounded border-border bg-background text-accent focus:ring-2 focus:ring-accent/40 accent-accent"
              />
              <span class="flex-1 min-w-0">
                <span class="text-sm font-medium block leading-tight truncate" title={id}>{id}</span
                >
                <span class="text-xs text-warning block">{t('backup.vmGone')}</span>
              </span>
            </label>
          {/each}
          {#each filteredVMs as vm (vm.id)}
            <label
              class="flex items-start gap-2 px-2 py-1.5 rounded cursor-pointer hover:bg-muted/40"
            >
              <input
                type="checkbox"
                checked={newTargetVMIDs.includes(vm.id)}
                onchange={(e) => {
                  const c = e.currentTarget.checked;
                  if (c) {
                    if (!newTargetVMIDs.includes(vm.id)) {
                      newTargetVMIDs = [...newTargetVMIDs, vm.id];
                    }
                  } else {
                    newTargetVMIDs = newTargetVMIDs.filter((id) => id !== vm.id);
                  }
                }}
                class="mt-0.5 h-4 w-4 rounded border-border bg-background text-accent focus:ring-2 focus:ring-accent/40 accent-accent"
              />
              <span class="flex-1 min-w-0">
                <span class="text-sm font-medium block leading-tight">{vm.name}</span>
                <span class="text-xs text-muted-foreground block"
                  >{['running', 'shutoff', 'paused'].includes(vm.state)
                    ? t('common.' + vm.state)
                    : vm.state}</span
                >
              </span>
            </label>
          {:else}
            <p class="text-sm text-muted-foreground px-2 py-3 text-center">
              {vmSearch ? t('backup.noVmsMatch') : t('backup.noVmsFound')}
            </p>
          {/each}
        </div>
        <p class="text-xs text-muted-foreground mt-1">
          {t('backup.nSelected', { n: newTargetVMIDs.length })}
        </p>
      {/if}
    </div>

    {#if newTargetType === 'sftp' || newTargetType === 's3'}
      <div class="pt-1 border-t border-border">
        <Switch
          bind:checked={newTargetVerifyOnWrite}
          label={t('backup.verifyOnWrite')}
          description={t('backup.verifyOnWriteDesc')}
        />
      </div>
    {:else if newTargetType === 'pbs'}
      <div class="pt-1 border-t border-border">
        <Switch
          checked={false}
          disabled
          label={t('backup.verifyOnWrite')}
          description={t('backup.pbsVerifyDisabled')}
        />
      </div>
    {/if}

    <div class="pt-1 border-t border-border space-y-3">
      <div>
        <span class="text-sm font-medium">{t('backup.compressionTitle')}</span>
        <p class="text-xs text-muted-foreground">{t('backup.compressionDesc')}</p>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div class="space-y-1.5">
          <Label for="target-compression">{t('backup.compression')}</Label>
          <select
            id="target-compression"
            bind:value={newTargetCompression}
            class="h-9 w-full rounded-lg border border-border bg-background px-2 text-sm"
          >
            <option value="zstd">{t('backup.compressionZstd')}</option>
            <option value="gzip">{t('backup.compressionGzip')}</option>
          </select>
        </div>
        {#if newTargetCompression === 'zstd'}
          <div class="space-y-1.5">
            <Label for="target-zstd-level">{t('backup.zstdLevel')}</Label>
            <Input
              id="target-zstd-level"
              type="number"
              min="0"
              max="22"
              bind:value={newTargetZstdLevel}
              placeholder={t('backup.zstdLevelDefault')}
            />
            <p class="text-[11px] text-muted-foreground">{t('backup.zstdLevelHint')}</p>
          </div>
        {/if}
      </div>
    </div>

    <div class="pt-1 border-t border-border space-y-3">
      <div>
        <span class="text-sm font-medium">{t('backup.retentionTitle')}</span>
        <p class="text-xs text-muted-foreground">{t('backup.retentionDesc')}</p>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
        <div class="space-y-1.5">
          <Label for="retention-keep-last">{t('backup.retentionKeepLast')}</Label>
          <Input
            id="retention-keep-last"
            type="number"
            min="0"
            bind:value={newTargetRetentionKeepLast}
            placeholder={t('backup.retentionUnlimited')}
          />
        </div>
        <div class="space-y-1.5">
          <Label for="retention-keep-days">{t('backup.retentionKeepDays')}</Label>
          <Input
            id="retention-keep-days"
            type="number"
            min="0"
            bind:value={newTargetRetentionKeepDays}
            placeholder={t('backup.retentionUnlimited')}
          />
        </div>
        <div class="space-y-1.5">
          <Label for="retention-keep-daily">{t('backup.retentionKeepDaily')}</Label>
          <Input
            id="retention-keep-daily"
            type="number"
            min="0"
            bind:value={newTargetRetentionKeepDaily}
            placeholder={t('backup.retentionUnlimited')}
          />
        </div>
        <div class="space-y-1.5">
          <Label for="retention-keep-weekly">{t('backup.retentionKeepWeekly')}</Label>
          <Input
            id="retention-keep-weekly"
            type="number"
            min="0"
            bind:value={newTargetRetentionKeepWeekly}
            placeholder={t('backup.retentionUnlimited')}
          />
        </div>
        <div class="space-y-1.5">
          <Label for="retention-keep-monthly">{t('backup.retentionKeepMonthly')}</Label>
          <Input
            id="retention-keep-monthly"
            type="number"
            min="0"
            bind:value={newTargetRetentionKeepMonthly}
            placeholder={t('backup.retentionUnlimited')}
          />
        </div>
      </div>
      <Alert variant="info" class="text-xs">{t('backup.retentionHint')}</Alert>
    </div>

    {#if editingTarget}
      <div class="pt-1 border-t border-border">
        <Switch
          bind:checked={newTargetEnabled}
          label={t('backup.enabled')}
          description={t('backup.enabledDesc')}
        />
      </div>
    {/if}
  </div>
</ConfirmDialog>

<AddScheduleDialog
  bind:open={showAddSchedule}
  {targets}
  schedule={editingSchedule}
  onCreated={load}
/>

<ConfirmDialog
  open={!!confirmDeleteTarget}
  title={t('backup.removeTargetTitle')}
  message={confirmDeleteTarget
    ? t('backup.removeTargetMsg', { name: confirmDeleteTarget.name })
    : ''}
  confirmLabel={t('backup.remove')}
  onConfirm={doDeleteTarget}
  onCancel={() => (confirmDeleteTarget = null)}
/>

<ConfirmDialog
  open={!!confirmDeleteSchedule}
  title={t('backup.removeScheduleTitle')}
  message={confirmDeleteSchedule
    ? t('backup.removeScheduleMsg', { name: confirmDeleteSchedule.name })
    : ''}
  confirmLabel={t('backup.remove')}
  onConfirm={doDeleteSchedule}
  onCancel={() => (confirmDeleteSchedule = null)}
/>

<ConfirmDialog
  open={!!confirmDeleteFile}
  title={t('backup.deleteFileTitle')}
  message={confirmDeleteFile ? t('backup.deleteFileMsg', { name: confirmDeleteFile.filename }) : ''}
  confirmLabel={t('backup.delete')}
  onConfirm={doDeleteFile}
  onCancel={() => (confirmDeleteFile = null)}
/>

<ConfirmDialog
  open={!!askDeleteRun}
  title={t('backup.deleteRunTitle')}
  message={t('backup.deleteRunMsg')}
  confirmLabel={t('backup.deleteRun')}
  onConfirm={doDeleteRun}
  onCancel={() => (askDeleteRun = null)}
/>

<ConfirmDialog
  open={syncConfirmOpen}
  title={t('backup.syncConfirmTitle')}
  message={t('backup.syncConfirmDesc', {
    orphans: syncReport?.orphan_files?.length || 0,
    ghosts: syncReport?.ghost_files?.length || 0,
  })}
  confirmLabel={t('backup.sync')}
  onConfirm={applySync}
  onCancel={() => {
    syncConfirmOpen = false;
    syncConfirmTarget = null;
    syncReport = null;
  }}
/>

<ConfirmDialog
  open={!!askDeleteConfigState}
  title={t('backup.deleteConfigTitle')}
  message={t('backup.deleteConfigMsg')}
  confirmLabel={t('backup.delete')}
  onConfirm={doDeleteConfig}
  onCancel={() => (askDeleteConfigState = null)}
/>

<!-- Verification result dialog -->
<Dialog.Root open={!!verifyResult} onOpenChange={(v) => !v && (verifyResult = null)}>
  <Dialog.Content class="sm:max-w-md [&>*]:min-w-0">
    <Dialog.Header>
      <Dialog.Title>{t('backup.verifyTitle')}</Dialog.Title>
      <Dialog.Description>{verifyResult?.name}</Dialog.Description>
    </Dialog.Header>
    {#if verifyResult}
      <div class="space-y-3 min-w-0">
        <div class="flex items-center gap-2 text-success text-sm font-medium">
          <svg
            class="w-4 h-4"
            fill="none"
            stroke="currentColor"
            stroke-width="2.5"
            viewBox="0 0 24 24"
            aria-hidden="true"><polyline points="20 6 9 17 4 12" /></svg
          >
          {t('backup.verifyOkText')}
        </div>
        <div class="grid grid-cols-[100px_1fr] gap-y-1 text-sm">
          <span class="text-muted-foreground">{t('common.size')}</span>
          <span class="tnum">{fmtBytes(verifyResult.size)}</span>
          <span class="text-muted-foreground">{t('backup.verifyModified')}</span>
          <span>{fmtDate(verifyResult.modified)}</span>
          {#if verifyResult.lastVerified}
            <span class="text-muted-foreground">{t('backup.verifiedAt')}</span>
            <span>{fmtDate(verifyResult.lastVerified)}</span>
          {/if}
        </div>
        <div>
          <div class="text-xs font-medium mb-1">SHA-256</div>
          <div class="flex items-center gap-2 min-w-0">
            <code class="flex-1 min-w-0 font-mono text-xs break-all bg-muted/40 rounded px-2 py-1.5"
              >{verifyResult.sha256}</code
            >
            <Button size="xs" variant="outline" onclick={copySha}>{t('common.copy')}</Button>
          </div>
        </div>
      </div>
    {/if}
    <Dialog.Footer>
      <Button class="w-full" onclick={() => (verifyResult = null)}>{t('common.ok')}</Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!--
  Restore-as-VM dialog. Replaces the old extract-only Restore
  flow: the operator picks a name + pool, the backend imports
  the archive as a new libvirt domain, and we navigate to the
  new VM's detail page on success.
-->
{#if browsing}
  <BackupFileBrowser
    targetId={browsing.target.id}
    filename={browsing.filename}
    label={displayVmName(browsing.filename) || browsing.filename}
    {vmLabel}
    onClose={() => (browsing = null)}
  />
{/if}

<Dialog.Root open={!!restoreForm} onOpenChange={(v) => !v && closeRestoreDialog()}>
  <Dialog.Content class="sm:max-w-md [&>*]:min-w-0">
    <Dialog.Header>
      <Dialog.Title>{t('backup.restoreAsVmTitle')}</Dialog.Title>
      <Dialog.Description>{t('backup.restoreAsVmDesc')}</Dialog.Description>
    </Dialog.Header>
    {#if restoreForm}
      <div class="space-y-3 min-w-0">
        <div class="text-xs text-muted-foreground min-w-0">
          {t('backup.sourceLabel')}
          {#if restoreForm.vm}
            <span class="font-medium text-foreground">{restoreForm.vm}</span>
          {/if}
          <span class="font-mono block truncate">{restoreForm.filename}</span>
        </div>
        {#if restoreForm.choices.length > 0}
          <div class="space-y-1.5 min-w-0" role="alert">
            <Label for="restore-pick">{t('backup.browse.pickVm')}</Label>
            <select
              id="restore-pick"
              value={restoreForm.pick}
              onchange={(e) => pickRestoreVm(e.currentTarget.value)}
              disabled={restoreLoading}
              class="input w-full min-w-0 max-w-full"
            >
              {#each restoreForm.choices as id (id)}
                <option value={id}>{vmLabel(id)}</option>
              {/each}
            </select>
          </div>
        {/if}
        <div class="space-y-1.5 min-w-0">
          <Label for="restore-name">{t('backup.vmNameLabel')}</Label>
          <Input
            id="restore-name"
            bind:value={restoreForm.name}
            placeholder="ubuntu-1-restored"
            disabled={restoreLoading}
            onkeydown={(e) => e.key === 'Enter' && submitRestore()}
          />
          <p class="text-xs text-muted-foreground">{t('backup.nameHint')}</p>
        </div>
        <div class="space-y-1.5 min-w-0">
          <Label for="restore-pool">{t('backup.storagePoolLabel')}</Label>
          <select
            id="restore-pool"
            bind:value={restoreForm.pool}
            disabled={restoreLoading}
            class="input w-full min-w-0 max-w-full"
          >
            {#each restorePools as p (p.name)}
              <option value={p.name}>{p.name} ({purposeLabel(p)})</option>
            {/each}
            {#if restorePools.length === 0}
              <option value="webkvm-disks">webkvm-disks</option>
            {/if}
          </select>
        </div>
        <div class="space-y-1.5 min-w-0">
          <Label for="restore-network">{t('backup.networkLabel')}</Label>
          <select
            id="restore-network"
            bind:value={restoreForm.network}
            disabled={restoreLoading}
            class="input w-full min-w-0 max-w-full"
          >
            <option value="">{t('backup.keepBackupNetwork')}</option>
            {#each restoreNetworks as net (net.name)}
              <option value={net.name}>{net.name}</option>
            {/each}
          </select>
        </div>
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 min-w-0">
          <div class="space-y-1.5 min-w-0">
            <Label for="restore-vcpus">{t('backup.vcpusLabel')}</Label>
            <Input
              id="restore-vcpus"
              type="number"
              min="1"
              max="64"
              bind:value={restoreForm.vcpus}
              placeholder={t('backup.keepOriginal')}
              disabled={restoreLoading}
            />
          </div>
          <div class="space-y-1.5 min-w-0">
            <Label for="restore-ram">{t('backup.ramMbLabel')}</Label>
            <Input
              id="restore-ram"
              type="number"
              min="512"
              step="1"
              bind:value={restoreForm.ramMB}
              placeholder={t('backup.keepOriginal')}
              disabled={restoreLoading}
            />
          </div>
        </div>
        <label class="flex items-center gap-2 text-sm cursor-pointer select-none">
          <input
            type="checkbox"
            bind:checked={restoreForm.autostart}
            disabled={restoreLoading}
            class="w-4 h-4 rounded border-border bg-background text-accent focus:ring-accent"
          />
          {t('backup.autostartLabel')}
        </label>
        {#if activeRestore}
          <ProgressBar
            value={activeRestore.pct}
            label={progressLabel(
              activeRestore.stage,
              activeRestore.stage_vars,
              activeRestore.message || t('backup.restoring'),
              t
            )}
            showValue
          />
        {/if}
      </div>
    {/if}
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={closeRestoreDialog} disabled={restoreLoading}>
        {t('common.cancel')}
      </Button>
      <Button onclick={submitRestore} disabled={restoreLoading || !restoreForm}>
        {#if restoreLoading}
          <Loader2 class="h-3.5 w-3.5 mr-1.5 animate-spin" />
          {t('backup.restoring')}
        {:else}
          {t('backup.restoreAsVmBtn')}
        {/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Restore checkpoint confirm -->
<ConfirmDialog
  open={!!askRestoreCheckpoint}
  title={t('backup.chainRestoreTitle')}
  message={askRestoreCheckpoint
    ? t('backup.chainRestoreMsg', { checkpoint: askRestoreCheckpoint.entry.name })
    : ''}
  confirmLabel={t('backup.chainRestore')}
  onConfirm={applyRestoreCheckpoint}
  onCancel={() => (askRestoreCheckpoint = null)}
/>

<!-- Delete chain confirm -->
<ConfirmDialog
  open={!!askDeleteChain}
  title={t('backup.chainDeleteTitle')}
  message={askDeleteChain
    ? t('backup.chainDeleteMsg', { vm: askDeleteChain.chain.vm_name || askDeleteChain.chain.vm_id })
    : ''}
  confirmLabel={t('backup.chainDelete')}
  onConfirm={applyDeleteChain}
  onCancel={() => (askDeleteChain = null)}
/>
