package maat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/version"
	"golang.org/x/sys/unix"
)

const AppUpdateManifestSchema = "sirsi.maat.app-update-action.v2"

// AppUpdateRecoveryCapability is the narrow read/resolve contract required of
// a rollback target. A signed helper reports this before package handoff; its
// exact package and helper identities bind the report to the selected bytes.
type AppUpdateRecoveryCapability struct {
	Schema            string `json:"schema"`
	ManifestSchema    string `json:"manifest_schema"`
	StoreMemorySchema string `json:"store_memory_schema"`
	PendingRead       bool   `json:"pending_read"`
	InstalledResolve  bool   `json:"installed_resolve"`
}

const AppUpdateRecoveryCapabilitySchema = "sirsi.maat.app-update-recovery.v1"

func CurrentAppUpdateRecoveryCapability() AppUpdateRecoveryCapability {
	return AppUpdateRecoveryCapability{Schema: AppUpdateRecoveryCapabilitySchema,
		ManifestSchema: AppUpdateManifestSchema, StoreMemorySchema: MemorySchema, PendingRead: true, InstalledResolve: true}
}

const appUpdateMinimumRelease = "0.24.115"

var appUpdateVersionRE = regexp.MustCompile(`^0\.[0-9]+\.[0-9]+$`)

// AppUpdateManifest binds the one supported whole-app install action to the
// exact current/candidate release pair, staged signed PKG, and canonical
// app/helper target. Its dependencies are a closed list, not caller supplied
// installer instructions. The version pair is the direction-bearing action
// evidence, preserving the existing persisted schema for down-revision reads.
type AppUpdateManifest struct {
	Schema                        string       `json:"schema"`
	StoreUUID                     string       `json:"store_uuid"`
	UID                           uint32       `json:"uid"`
	Release                       string       `json:"release"`
	PackageName                   string       `json:"package_name"`
	PackageURL                    string       `json:"package_url"`
	PackagePath                   string       `json:"package_path"`
	PackageSHA256                 string       `json:"package_sha256"`
	PackageDevice                 uint64       `json:"package_device"`
	PackageInode                  uint64       `json:"package_inode"`
	PackageBytes                  int64        `json:"package_bytes"`
	InstallerIdentity             string       `json:"installer_identity"`
	Notarization                  string       `json:"notarization"`
	TargetBundleID                string       `json:"target_bundle_id"`
	TargetAppPath                 string       `json:"target_app_path"`
	TargetHelperPath              string       `json:"target_helper_path"`
	ExpectedInstalledHelperSHA256 string       `json:"expected_installed_helper_sha256"`
	ExpectedEmbeddedHelperSHA256  string       `json:"expected_embedded_helper_sha256"`
	ExpectedAppCDHash             string       `json:"expected_app_cdhash"`
	CurrentRelease                string       `json:"current_release"`
	CurrentHelperSHA256           string       `json:"current_helper_sha256"`
	CandidateVersion              version.Info `json:"candidate_version"`
	LiveRouterSchema              int          `json:"live_router_schema"`
	Dependencies                  []string     `json:"dependencies"`
	ObservedAtUTC                 time.Time    `json:"observed_at_utc"`
}

func (m AppUpdateManifest) validate(fresh bool) error {
	if m.Schema != AppUpdateManifestSchema || !validUUID(m.StoreUUID) || m.UID != uint32(os.Geteuid()) ||
		!appUpdateVersionRE.MatchString(m.Release) || !appUpdateVersionRE.MatchString(m.CurrentRelease) ||
		m.Release == m.CurrentRelease ||
		m.PackageName != "SirsiPantheon-"+m.Release+"-arm64.pkg" || m.PackageURL != "https://github.com/SirsiMaster/sirsi-pantheon/releases/download/v"+m.Release+"/"+m.PackageName || !filepathIsCanonicalAbsolute(m.PackagePath) ||
		filepath.Base(m.PackagePath) != m.PackageName || !strings.HasPrefix(filepath.Base(filepath.Dir(m.PackagePath)), "sirsi-maintenance-installer-") ||
		!validDigest(m.PackageSHA256) || m.PackageDevice == 0 || m.PackageInode == 0 || m.PackageBytes <= 0 || m.PackageBytes > 1<<30 ||
		m.InstallerIdentity != "Developer ID Installer: Sirsi Technologies Inc. (9D382WV988)" ||
		m.Notarization != "Notarized Developer ID" || m.TargetBundleID != "ai.sirsi.pantheon" ||
		m.TargetAppPath != "/Applications/Pantheon.app" || m.TargetHelperPath != "/usr/local/libexec/sirsi-pantheon/sirsi" ||
		!validDigest(m.ExpectedInstalledHelperSHA256) || !validDigest(m.ExpectedEmbeddedHelperSHA256) ||
		m.ExpectedEmbeddedHelperSHA256 != m.ExpectedInstalledHelperSHA256 || !validCDHash(m.ExpectedAppCDHash) || !validDigest(m.CurrentHelperSHA256) ||
		m.CandidateVersion.Binary != "sirsi" || strings.TrimPrefix(m.CandidateVersion.Version, "v") != m.Release ||
		m.CandidateVersion.Commit == "" || m.CandidateVersion.Commit == "none" || m.CandidateVersion.Dirty ||
		m.CandidateVersion.RouterSchemaMax <= 0 || m.CandidateVersion.Path != "" || m.LiveRouterSchema < 0 ||
		m.CandidateVersion.RouterSchemaMax < m.LiveRouterSchema ||
		len(m.Dependencies) != 2 || m.Dependencies[0] != m.TargetAppPath || m.Dependencies[1] != m.TargetHelperPath ||
		m.ObservedAtUTC.IsZero() || m.ObservedAtUTC.Location() != time.UTC {
		return errors.New("maat memory: invalid whole-app update manifest")
	}
	minimumOrder, err := appUpdateVersionOrder(m.Release, appUpdateMinimumRelease)
	if err != nil || minimumOrder < 0 {
		return errors.New("maat memory: selected whole-app package is below the supported protocol release floor")
	}
	if fresh && (time.Since(m.ObservedAtUTC) > 2*time.Minute || time.Until(m.ObservedAtUTC) > 10*time.Second) {
		return errors.New("maat memory: whole-app update observation is stale")
	}
	return nil
}

func appUpdateVersionOrder(a, b string) (int, error) {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i := range left {
		lv, err := strconv.Atoi(left[i])
		if err != nil {
			return 0, errors.New("invalid release component")
		}
		rv, err := strconv.Atoi(right[i])
		if err != nil {
			return 0, errors.New("invalid release component")
		}
		if lv < rv {
			return -1, nil
		}
		if lv > rv {
			return 1, nil
		}
	}
	return 0, nil
}

func (m AppUpdateManifest) Digest() (string, error) {
	if err := m.validate(false); err != nil {
		return "", err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("maat memory: encode whole-app update manifest: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type AppUpdateAttempt struct {
	Schema                 string                    `json:"schema"`
	ID                     string                    `json:"id"`
	Manifest               AppUpdateManifest         `json:"manifest"`
	ActionManifestSHA256   string                    `json:"action_manifest_sha256"`
	PreflightReceipt       PreflightReceiptReference `json:"preflight_receipt"`
	RegistrySnapshotSHA256 string                    `json:"registry_snapshot_sha256"`
	StartedAtUTC           time.Time                 `json:"started_at_utc"`
}

type AppUpdateObservation struct {
	Release                 string    `json:"release"`
	BundleID                string    `json:"bundle_id"`
	AppPath                 string    `json:"app_path"`
	HelperPath              string    `json:"helper_path"`
	HelperSHA256            string    `json:"helper_sha256"`
	EmbeddedHelperSHA256    string    `json:"embedded_helper_sha256"`
	AppCDHash               string    `json:"app_cdhash"`
	AppSignatureVerified    bool      `json:"app_signature_verified"`
	HelperSignatureVerified bool      `json:"helper_signature_verified"`
	DependenciesPresent     bool      `json:"dependencies_present"`
	ObservedAtUTC           time.Time `json:"observed_at_utc"`
}

type AppUpdateOutcome struct {
	Schema           string               `json:"schema"`
	AttemptID        string               `json:"attempt_id"`
	Determination    string               `json:"determination"`
	NotInvokedReason string               `json:"not_invoked_reason,omitempty"`
	Observation      AppUpdateObservation `json:"observation"`
	RecordedAtUTC    time.Time            `json:"recorded_at_utc"`
}

var ErrNoIncompleteAppUpdateAttempt = errors.New("maat memory: no incomplete whole-app update attempt")

func (s *Store) PreflightAppUpdate(manifest AppUpdateManifest) (PreflightReceipt, error) {
	if s == nil || manifest.StoreUUID != s.storeUUID {
		return PreflightReceipt{}, errors.New("maat memory: whole-app update is not bound to this initialized store")
	}
	if err := manifest.validate(true); err != nil {
		return PreflightReceipt{}, err
	}
	digest, err := manifest.Digest()
	if err != nil {
		return PreflightReceipt{}, err
	}
	return s.preflightBound(Scope{Component: "pantheon", Profile: "local-macos", Operation: "update-whole-app"}, digest, resolveMemoryGuard)
}

// BeginAppUpdateAttempt makes the complete reviewed receipt and exact PKG
// identity durable under the existing Store lock before Installer handoff.
// The caller must not hold or re-enter this Store from an external callback.

func (s *Store) BeginAppUpdateAttempt(manifest AppUpdateManifest, stored StoredPreflightReceipt) (AppUpdateAttempt, error) {
	receipt, receiptErr := stored.Receipt()
	reference := stored.Reference()
	if s == nil || s.attemptsFD < 0 || manifest.StoreUUID != s.storeUUID || manifest.validate(true) != nil ||
		receiptErr != nil || receipt.validate() != nil || receipt.Decision != PreflightPass {
		return AppUpdateAttempt{}, errors.New("maat memory: whole-app update requires a passing exact-scope preflight")
	}
	digest, err := manifest.Digest()
	if err != nil || receipt.Action != (Scope{Component: "pantheon", Profile: "local-macos", Operation: "update-whole-app"}) || receipt.ActionManifestSHA256 != digest {
		return AppUpdateAttempt{}, errors.New("maat memory: preflight receipt does not bind the exact whole-app update")
	}
	receiptDigest, err := receipt.Digest()
	if err != nil || reference.ReceiptSHA256 != receiptDigest || reference.ActionSHA256 != digest ||
		reference.RegistrySHA256 != receipt.RegistrySnapshotSHA256 || reference.RegistrySnapshotVersion != receipt.RegistrySnapshotVersion ||
		reference.Action != receipt.Action || reference.StoreBinding.State != "initialized" || reference.StoreBinding.StoreUUID != s.storeUUID {
		return AppUpdateAttempt{}, errors.New("maat memory: stored receipt handle does not bind this whole-app update and initialized store")
	}
	if err := s.lock(unix.LOCK_EX); err != nil {
		return AppUpdateAttempt{}, err
	}
	defer s.unlock()
	retained, err := s.readPreflightReceiptLocked(reference.ReceiptSHA256)
	if err != nil || digestEqual(retained, receipt) != nil {
		return AppUpdateAttempt{}, errors.New("maat memory: exact committed whole-app preflight receipt is unavailable or changed")
	}
	current, err := s.preflightBoundLocked(receipt.Action, digest, resolveMemoryGuard)
	if err != nil || current.Decision != PreflightPass || current.ActionManifestSHA256 != receipt.ActionManifestSHA256 || current.RegistrySnapshotSHA256 != receipt.RegistrySnapshotSHA256 {
		return AppUpdateAttempt{}, errors.New("maat memory: whole-app update preflight is stale or no longer passing")
	}
	if _, err := s.pendingLivenessWatchAttemptLocked(); err == nil {
		return AppUpdateAttempt{}, errors.New("maat memory: an incomplete liveness-watch installation must be inspected before an app update")
	} else if !errors.Is(err, ErrNoIncompleteLivenessWatchAttempt) {
		return AppUpdateAttempt{}, fmt.Errorf("maat memory: shared attempt history is unverifiable: %w", err)
	}
	if _, err := s.pendingBinaryUpdateAttemptLocked(); err == nil {
		return AppUpdateAttempt{}, errors.New("maat memory: an incomplete binary update must be inspected before an app update")
	} else if !errors.Is(err, ErrNoIncompleteBinaryUpdateAttempt) {
		return AppUpdateAttempt{}, fmt.Errorf("maat memory: shared attempt history is unverifiable: %w", err)
	}
	if err := s.ensureNoConflictingRawSelfUpdateLocked(); err != nil {
		return AppUpdateAttempt{}, err
	}
	if _, err := s.pendingAppUpdateAttemptLocked(); err == nil {
		return AppUpdateAttempt{}, errors.New("maat memory: an incomplete whole-app update handoff must be inspected before another update")
	} else if !errors.Is(err, ErrNoIncompleteAppUpdateAttempt) {
		return AppUpdateAttempt{}, err
	}
	id, err := newStoreUUID()
	if err != nil {
		return AppUpdateAttempt{}, err
	}
	attempt := AppUpdateAttempt{Schema: MemorySchema, ID: id, Manifest: manifest, ActionManifestSHA256: digest,
		PreflightReceipt: reference, RegistrySnapshotSHA256: receipt.RegistrySnapshotSHA256,
		StartedAtUTC: time.Now().UTC()}
	data, err := json.Marshal(attempt)
	if err != nil {
		return AppUpdateAttempt{}, err
	}
	if err := s.createOrVerify("attempts", s.attemptsFD, id+".app-update-started.json", data); err != nil {
		return AppUpdateAttempt{}, fmt.Errorf("maat memory: persist durable whole-app update intent: %w", err)
	}
	return attempt, nil
}

func (s *Store) PendingAppUpdateAttempt() (AppUpdateAttempt, error) {
	if err := s.lock(unix.LOCK_EX); err != nil {
		return AppUpdateAttempt{}, err
	}
	defer s.unlock()
	if err := s.recoverPreparedAppUpdateWritesLocked(); err != nil {
		return AppUpdateAttempt{}, err
	}
	return s.pendingAppUpdateAttemptLocked()
}

func (s *Store) pendingAppUpdateAttemptLocked() (AppUpdateAttempt, error) {
	if err := s.recoverPreparedAppUpdateWritesLocked(); err != nil {
		return AppUpdateAttempt{}, err
	}
	if _, err := s.verifyWriteJournal(); err != nil {
		return AppUpdateAttempt{}, fmt.Errorf("maat memory: whole-app update history is unverifiable: %w", err)
	}
	// The app adapter shares this namespace with G01's closed liveness
	// lifecycle. Validate its typed attempt, projection, intake and disposition
	// records before treating them as settled history; a real pending action
	// still fences a new app update.
	if _, err := s.pendingLivenessWatchProjectionsLocked(); err != nil {
		return AppUpdateAttempt{}, fmt.Errorf("maat memory: shared liveness history is unverifiable: %w", err)
	}
	if _, err := s.pendingLivenessWatchAttemptRowsLocked(); err == nil {
		return AppUpdateAttempt{}, errors.New("maat memory: an incomplete liveness-watch action must be inspected before an app update")
	} else if !errors.Is(err, ErrNoIncompleteLivenessWatchAttempt) {
		return AppUpdateAttempt{}, fmt.Errorf("maat memory: shared liveness history is unverifiable: %w", err)
	}
	names, err := s.readDirectoryNames(s.attemptsFD)
	if err != nil {
		return AppUpdateAttempt{}, err
	}
	started := map[string]AppUpdateAttempt{}
	completed := map[string]AppUpdateOutcome{}
	for _, name := range names {
		switch {
		case strings.HasSuffix(name, ".app-update-started.json"):
			id := strings.TrimSuffix(name, ".app-update-started.json")
			if !validUUID(id) {
				return AppUpdateAttempt{}, errors.New("maat memory: malformed whole-app update attempt namespace")
			}
			data, err := s.readExact(s.attemptsFD, name)
			if err != nil {
				return AppUpdateAttempt{}, err
			}
			var attempt AppUpdateAttempt
			if json.Unmarshal(data, &attempt) != nil || s.validateAppUpdateAttemptLocked(attempt, id) != nil {
				return AppUpdateAttempt{}, errors.New("maat memory: invalid whole-app update attempt record")
			}
			started[id] = attempt
		case strings.HasSuffix(name, ".app-update-outcome.json"):
			id := strings.TrimSuffix(name, ".app-update-outcome.json")
			if !validUUID(id) {
				return AppUpdateAttempt{}, errors.New("maat memory: malformed whole-app update outcome namespace")
			}
			data, err := s.readExact(s.attemptsFD, name)
			if err != nil {
				return AppUpdateAttempt{}, err
			}
			var outcome AppUpdateOutcome
			if json.Unmarshal(data, &outcome) != nil || outcome.Schema != MemorySchema || outcome.AttemptID != id || outcome.RecordedAtUTC.IsZero() {
				return AppUpdateAttempt{}, errors.New("maat memory: invalid whole-app update outcome record")
			}
			completed[id] = outcome
		case strings.HasSuffix(name, ".started.json"), strings.HasSuffix(name, ".outcome.json"),
			strings.HasSuffix(name, ".projection.json"), strings.HasSuffix(name, ".projection-receipt.json"):
			// The liveness-watch owner validates its own closed record shapes.
		case isDiagnosticRecordLeaf(name):
			// The shared owner scans above already validated these exact O7
			// record/request names and their full custody; do not reinterpret
			// their settled history as an app-update attempt or skip unknowns.
		case localAttemptLeaf(name), localDispositionAttemptLeaf(name):
			// The G01 validators above have already checked these exact closed
			// record names and their bytes; settled history is retained unchanged.
		default:
			return AppUpdateAttempt{}, errors.New("maat memory: unrecognized attempt namespace entry")
		}
	}
	var pending *AppUpdateAttempt
	for id, attempt := range started {
		if outcome, ok := completed[id]; ok {
			if validateAppUpdateOutcome(outcome, attempt) != nil {
				return AppUpdateAttempt{}, errors.New("maat memory: whole-app update outcome does not bind its attempt")
			}
			continue
		}
		if pending != nil {
			return AppUpdateAttempt{}, errors.New("maat memory: multiple incomplete whole-app updates require inspection")
		}
		pending = &attempt
	}
	for id := range completed {
		if _, ok := started[id]; !ok {
			return AppUpdateAttempt{}, errors.New("maat memory: whole-app update outcome has no matching attempt")
		}
	}
	if pending == nil {
		return AppUpdateAttempt{}, ErrNoIncompleteAppUpdateAttempt
	}
	return *pending, nil
}

func (s *Store) RecordAppUpdateInstalled(attempt AppUpdateAttempt, observation AppUpdateObservation) (AppUpdateOutcome, error) {
	if s == nil || s.attemptsFD < 0 || validateAppUpdateAttempt(attempt, attempt.ID, s.storeUUID) != nil {
		return AppUpdateOutcome{}, errors.New("maat memory: invalid whole-app update attempt reference")
	}
	if err := s.lock(unix.LOCK_EX); err != nil {
		return AppUpdateOutcome{}, err
	}
	defer s.unlock()
	pending, err := s.pendingAppUpdateAttemptLocked()
	if err != nil || pending.ID != attempt.ID || !sameAppUpdateAttempt(pending, attempt) {
		return AppUpdateOutcome{}, errors.New("maat memory: whole-app update is not the unique incomplete attempt")
	}
	if !appUpdateObservationFresh(attempt, observation, time.Now()) || !appUpdateObservationMatches(pending.Manifest, observation) {
		return AppUpdateOutcome{}, errors.New("maat memory: installed target, signature, dependency, or version readback does not match the reviewed update; handoff remains unresolved")
	}
	outcome := AppUpdateOutcome{Schema: MemorySchema, AttemptID: attempt.ID, Determination: "installed", Observation: observation, RecordedAtUTC: time.Now().UTC()}
	if err := validateAppUpdateOutcome(outcome, pending); err != nil {
		return AppUpdateOutcome{}, err
	}
	data, err := json.Marshal(outcome)
	if err != nil {
		return AppUpdateOutcome{}, err
	}
	if err := s.createOrVerify("attempts", s.attemptsFD, attempt.ID+".app-update-outcome.json", data); err != nil {
		return AppUpdateOutcome{}, fmt.Errorf("maat memory: installed update readback remains unresolved: %w", err)
	}
	return outcome, nil
}

// RecordAppUpdateNotInvoked closes only a typed refusal that occurred before
// the native Installer handoff. It preserves the attempt and never classifies
// an error returned by the handoff itself as not-invoked.
func (s *Store) RecordAppUpdateNotInvoked(attempt AppUpdateAttempt, reason string) (AppUpdateOutcome, error) {
	if s == nil || s.attemptsFD < 0 || validateAppUpdateAttempt(attempt, attempt.ID, s.storeUUID) != nil ||
		(reason != "package-revalidation-refused" && reason != "schema-revalidation-refused" && reason != "target-revalidation-refused") {
		return AppUpdateOutcome{}, errors.New("maat memory: invalid known-not-invoked update disposition")
	}
	if err := s.lock(unix.LOCK_EX); err != nil {
		return AppUpdateOutcome{}, err
	}
	defer s.unlock()
	pending, err := s.pendingAppUpdateAttemptLocked()
	if err != nil || pending.ID != attempt.ID || !sameAppUpdateAttempt(pending, attempt) {
		return AppUpdateOutcome{}, errors.New("maat memory: known-not-invoked disposition does not bind the unique retained attempt")
	}
	outcome := AppUpdateOutcome{Schema: MemorySchema, AttemptID: attempt.ID, Determination: "not-invoked",
		NotInvokedReason: reason, RecordedAtUTC: time.Now().UTC()}
	if err := validateAppUpdateOutcome(outcome, pending); err != nil {
		return AppUpdateOutcome{}, err
	}
	data, err := json.Marshal(outcome)
	if err != nil {
		return AppUpdateOutcome{}, err
	}
	if err := s.createOrVerify("attempts", s.attemptsFD, attempt.ID+".app-update-outcome.json", data); err != nil {
		return AppUpdateOutcome{}, fmt.Errorf("maat memory: known-not-invoked fact remains prepared and must be recovered exactly: %w", err)
	}
	return outcome, nil
}

func validateAppUpdateAttempt(attempt AppUpdateAttempt, id, storeUUID string) error {
	digest, err := attempt.Manifest.Digest()
	reference := attempt.PreflightReceipt
	if err != nil || attempt.Schema != MemorySchema || attempt.ID != id || attempt.Manifest.StoreUUID != storeUUID ||
		digest != attempt.ActionManifestSHA256 || !validDigest(reference.ReceiptSHA256) || reference.ActionSHA256 != digest ||
		!validDigest(reference.RegistrySHA256) || reference.RegistrySnapshotVersion != 2 ||
		reference.Action != (Scope{Component: "pantheon", Profile: "local-macos", Operation: "update-whole-app"}) ||
		reference.StoreBinding.State != "initialized" || reference.StoreBinding.StoreUUID != storeUUID ||
		attempt.RegistrySnapshotSHA256 != reference.RegistrySHA256 || attempt.StartedAtUTC.IsZero() || attempt.StartedAtUTC.Location() != time.UTC {
		return errors.New("maat memory: invalid whole-app update attempt identity")
	}
	return nil
}

func (s *Store) validateAppUpdateAttemptLocked(attempt AppUpdateAttempt, id string) error {
	if err := validateAppUpdateAttempt(attempt, id, s.storeUUID); err != nil {
		return err
	}
	return s.validateAppUpdateAttemptReceiptLockedWith(attempt, s.readPreflightReceiptLocked)
}

// Prepared app-update recovery may allow one current target intent in the
// WAL. It still validates every unrelated write and proves receipt custody
// from the exact committed object without invoking the ordinary clean-WAL
// gate a second time.
func (s *Store) validateAppUpdateAttemptForPreparedWriteLocked(attempt AppUpdateAttempt, id, preparedKey string) error {
	if err := validateAppUpdateAttempt(attempt, id, s.storeUUID); err != nil {
		return err
	}
	if !validDigest(preparedKey) {
		return errors.New("maat memory: invalid prepared app-update recovery key")
	}
	if _, err := s.verifyWriteJournalAllow(preparedKey); err != nil {
		return err
	}
	return s.validateAppUpdateAttemptReceiptLockedWith(attempt, s.readPreflightReceiptObjectLocked)
}

func (s *Store) validateAppUpdateAttemptReceiptLockedWith(attempt AppUpdateAttempt, readReceipt func(string) (PreflightReceipt, error)) error {
	reference := attempt.PreflightReceipt
	receipt, err := readReceipt(reference.ReceiptSHA256)
	if err != nil {
		return err
	}
	digest, err := receipt.Digest()
	if err != nil || receipt.Decision != PreflightPass || digest != reference.ReceiptSHA256 ||
		receipt.Action != reference.Action || receipt.ActionManifestSHA256 != reference.ActionSHA256 ||
		receipt.RegistrySnapshotSHA256 != reference.RegistrySHA256 || receipt.RegistrySnapshotVersion != reference.RegistrySnapshotVersion {
		return errors.New("maat memory: whole-app attempt does not bind its exact committed passing receipt")
	}
	return nil
}

func validateAppUpdateOutcome(outcome AppUpdateOutcome, attempt AppUpdateAttempt) error {
	if outcome.Schema != MemorySchema || outcome.AttemptID != attempt.ID || outcome.RecordedAtUTC.IsZero() || outcome.RecordedAtUTC.Location() != time.UTC {
		return errors.New("maat memory: invalid whole-app update outcome identity")
	}
	switch outcome.Determination {
	case "installed":
		if outcome.NotInvokedReason != "" || !outcome.RecordedAtUTC.After(outcome.Observation.ObservedAtUTC) ||
			!outcome.Observation.ObservedAtUTC.After(attempt.StartedAtUTC) || !appUpdateObservationMatches(attempt.Manifest, outcome.Observation) {
			return errors.New("maat memory: invalid installed whole-app update outcome")
		}
	case "not-invoked":
		if !outcome.RecordedAtUTC.After(attempt.StartedAtUTC) || (outcome.NotInvokedReason != "package-revalidation-refused" && outcome.NotInvokedReason != "schema-revalidation-refused" && outcome.NotInvokedReason != "target-revalidation-refused") {
			return errors.New("maat memory: invalid known-not-invoked update reason")
		}
		if outcome.Observation != (AppUpdateObservation{}) {
			return errors.New("maat memory: known-not-invoked update must not claim installed observation")
		}
	default:
		return errors.New("maat memory: unknown whole-app update outcome")
	}
	return nil
}

func validCDHash(value string) bool {
	if len(value) != 40 || strings.ToLower(value) != value {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 20
}

func appUpdateObservationMatches(manifest AppUpdateManifest, observation AppUpdateObservation) bool {
	return observation.Release == manifest.Release && observation.BundleID == manifest.TargetBundleID &&
		observation.AppPath == manifest.TargetAppPath && observation.HelperPath == manifest.TargetHelperPath &&
		observation.HelperSHA256 == manifest.ExpectedInstalledHelperSHA256 && observation.AppSignatureVerified &&
		observation.EmbeddedHelperSHA256 == manifest.ExpectedEmbeddedHelperSHA256 && observation.AppCDHash == manifest.ExpectedAppCDHash &&
		observation.HelperSignatureVerified && observation.DependenciesPresent && !observation.ObservedAtUTC.IsZero() && observation.ObservedAtUTC.Location() == time.UTC
}

func appUpdateObservationFresh(attempt AppUpdateAttempt, observation AppUpdateObservation, now time.Time) bool {
	age := now.Sub(observation.ObservedAtUTC)
	return observation.ObservedAtUTC.Location() == time.UTC && observation.ObservedAtUTC.After(attempt.StartedAtUTC) &&
		age <= 2*time.Minute && age >= 0
}

func sameAppUpdateAttempt(a, b AppUpdateAttempt) bool {
	aBytes, aErr := json.Marshal(a)
	bBytes, bErr := json.Marshal(b)
	return aErr == nil && bErr == nil && string(aBytes) == string(bBytes)
}

// recoverPreparedAppUpdateWritesLocked only closes the exact WAL commit phase
// when the named leaf already contains the bytes named by its prepared intent.
// A missing or different leaf stays unresolved; this is not a replay authority.
func (s *Store) recoverPreparedAppUpdateWritesLocked() error {
	if s == nil || s.writesFD < 0 {
		return errors.New("maat memory: store is closed")
	}
	names, err := s.readDirectoryNames(s.writesFD)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".prepared.json") {
			continue
		}
		key := strings.TrimSuffix(name, ".prepared.json")
		if !validDigest(key) {
			return errors.New("maat memory: malformed prepared write record")
		}
		data, err := s.readExact(s.writesFD, name)
		if err != nil {
			return err
		}
		var intent writeIntent
		if json.Unmarshal(data, &intent) != nil || intent.Key != key || intent.validate() != nil {
			return errors.New("maat memory: invalid prepared write record")
		}
		if intent.Namespace != "attempts" {
			continue
		}
		startedLeaf := strings.HasSuffix(intent.Leaf, ".app-update-started.json")
		outcomeLeaf := strings.HasSuffix(intent.Leaf, ".app-update-outcome.json")
		if !startedLeaf && !outcomeLeaf {
			continue
		}
		id := strings.TrimSuffix(intent.Leaf, ".app-update-started.json")
		if outcomeLeaf {
			id = strings.TrimSuffix(intent.Leaf, ".app-update-outcome.json")
		}
		if !validUUID(id) {
			return errors.New("maat memory: malformed prepared app-update attempt identity")
		}
		if _, err := s.readExact(s.writesFD, intent.Key+".committed.json"); err == nil {
			continue
		} else if !errors.Is(err, unix.ENOENT) {
			return err
		}
		leaf, err := s.readExact(s.attemptsFD, intent.Leaf)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256(leaf)
		if len(leaf) != intent.ByteLength || hex.EncodeToString(sum[:]) != intent.SHA256 {
			return errors.New("maat memory: prepared app-update leaf differs; exact recovery refused")
		}
		if startedLeaf {
			var attempt AppUpdateAttempt
			if json.Unmarshal(leaf, &attempt) != nil || s.validateAppUpdateAttemptForPreparedWriteLocked(attempt, id, intent.Key) != nil {
				return errors.New("maat memory: prepared app-update attempt is not a valid typed record")
			}
		} else {
			started, err := s.readExact(s.attemptsFD, id+".app-update-started.json")
			if err != nil {
				return errors.New("maat memory: prepared app-update outcome has no exact started attempt")
			}
			var attempt AppUpdateAttempt
			var outcome AppUpdateOutcome
			if json.Unmarshal(started, &attempt) != nil || s.validateAppUpdateAttemptForPreparedWriteLocked(attempt, id, intent.Key) != nil ||
				json.Unmarshal(leaf, &outcome) != nil || validateAppUpdateOutcome(outcome, attempt) != nil {
				return errors.New("maat memory: prepared app-update outcome is not a valid typed record")
			}
		}
		if err := s.createOrVerify("attempts", s.attemptsFD, intent.Leaf, leaf); err != nil {
			return fmt.Errorf("maat memory: recover exact prepared app-update write: %w", err)
		}
	}
	return nil
}
