// Package reportapi defines the read-only contract between the daemon's local
// report socket and the separately packaged node report. Both sides build from
// it, so it contains no daemon logic and imports no package of this module.
//
// A pointer field is nil, and null in JSON, when the value is unknown.
package reportapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"
)

const (
	// SocketPath is the daemon's report socket.
	SocketPath = "/run/resman-report/daemon.sock"
	// ProtocolHeader carries ProtocolVersion in every response.
	ProtocolHeader = "Resman-Report-Protocol"
	// ProtocolVersion changes when an existing field changes meaning.
	ProtocolVersion = 1
	// MaxResponseBytes bounds one response body on both sides.
	MaxResponseBytes = 8 << 20
)

// Routes served by the report socket. All accept GET only.
const (
	PathAccessPolicy = "/v1/access-policy" // UID 0 only.
	PathListener     = "/v1/listener"
	PathStatus       = "/v1/status"
	PathCurrentUsers = "/v1/users/current"
)

// AccessPolicy lists the groups whose members may sign in to the report.
type AccessPolicy struct {
	Groups     []string `json:"groups"`
	Generation string   `json:"generation"` // SHA-256 of the groups.
}

// NewAccessPolicy sorts a copy of groups and identifies the resulting list.
func NewAccessPolicy(groups []string) AccessPolicy {
	sorted := append([]string{}, groups...)
	slices.Sort(sorted)
	var encoded []byte
	for _, group := range sorted {
		// The length prefix keeps names that contain a separator distinct.
		encoded = fmt.Appendf(encoded, "%d:%s", len(group), group)
	}
	sum := sha256.Sum256(encoded)
	return AccessPolicy{Groups: sorted, Generation: hex.EncodeToString(sum[:])}
}

// Listener holds the HTTPS settings of the report service.
type Listener struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
}

// Status describes the host and the enforcement that is in force now.
type Status struct {
	Host          string `json:"host"`
	ServerRole    string `json:"server_role"`
	DaemonVersion string `json:"daemon_version"`
	// TimeZone is the IANA name of the host zone, or a fixed offset such as
	// "UTC+01:00" when the host does not name its zone.
	TimeZone string    `json:"time_zone"`
	Now      time.Time `json:"now"`
	// SampledAt is when the observed users were last measured.
	SampledAt time.Time `json:"sampled_at"`
	// ObservationMaxGapSeconds is the longest time between two observations that
	// still gives CPU use. A client that asks less often reads unknown values.
	ObservationMaxGapSeconds int `json:"observation_max_gap_seconds"`

	EnforcementMode   string `json:"enforcement_mode"`
	EnforcementReason string `json:"enforcement_reason"`
	BlockReason       string `json:"block_reason"`

	// Limits observed in force. Since is null while the limits are inactive.
	CPULimitsActive      bool       `json:"cpu_limits_active"`
	ResourceLimitsActive bool       `json:"resource_limits_active"`
	CPULimitsSince       *time.Time `json:"cpu_limits_since"`
	ResourceLimitsSince  *time.Time `json:"resource_limits_since"`

	HostCPUPercent *float64 `json:"host_cpu_percent"` // Share of all cores, 0 to 100.
	// HostCPUSampledAt is set only when HostCPUPercent comes from the latest control
	// cycle, because no live value was available. It is in terms of Now.
	HostCPUSampledAt *time.Time `json:"host_cpu_sampled_at"`
	TotalCores       int        `json:"total_cores"`
	MemoryUsedMB     *float64   `json:"memory_used_mb"`
	MemoryTotalMB    *float64   `json:"memory_total_mb"`

	ObservedUsers int `json:"observed_users"`
	// Users with at least one limit in force, then with each kind of limit.
	LimitedUsers    int `json:"limited_users"`
	CPULimitedUsers int `json:"cpu_limited_users"`
	RAMLimitedUsers int `json:"ram_limited_users"`
	IOLimitedUsers  int `json:"io_limited_users"`

	History             HistoryState `json:"history"`
	RawRetentionDays    int          `json:"raw_retention_days"`
	RollupRetentionDays int          `json:"rollup_retention_days"`

	// PolicyGeneration equals AccessPolicy.Generation, so a peer that may not
	// read the groups still notices that they changed.
	PolicyGeneration string `json:"policy_generation"`
}

// CurrentUser is the latest observation of one user with running processes.
type CurrentUser struct {
	UID      int    `json:"uid"`
	Username string `json:"username"`
	// CPUPercent is relative to one core: 250 means two and a half cores.
	CPUPercent  *float64 `json:"cpu_percent"`
	MemoryBytes *uint64  `json:"memory_bytes"`
	Processes   *int     `json:"processes"`
	// Totals over the lifetime of the processes running now. Calls are read and
	// write system calls, not block-device operations.
	IOReadBytes  *uint64 `json:"io_read_bytes"`
	IOWriteBytes *uint64 `json:"io_write_bytes"`
	IOReadCalls  *uint64 `json:"io_read_calls"`
	IOWriteCalls *uint64 `json:"io_write_calls"`

	CPU LimitState `json:"cpu"`
	RAM LimitState `json:"ram"`
	IO  LimitState `json:"io"`
	// CPUPointsClass is empty until a control cycle has classified the user.
	CPUPointsClass string `json:"cpu_points_class"`
}

// LimitState keeps policy, decision and observation apart for one resource.
type LimitState struct {
	Eligible  bool `json:"eligible"`  // Policy may limit the user.
	Requested bool `json:"requested"` // The control cycle asked for a limit.
	Active    bool `json:"active"`    // A limit is observed in force.
}
