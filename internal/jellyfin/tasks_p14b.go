package jellyfin

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// --- DTO types matching the pinned Jellyfin 10.10.7 contract schemas ---

// NameIdPair matches Jellyfin.Model.Entities.NameIdPair.
type NameIdPair struct {
	Name string  `json:"Name"`
	Id   *string `json:"Id,omitempty"`
}

// TaskTriggerInfo matches Jellyfin.Model.Tasks.TaskTriggerInfo.
type TaskTriggerInfo struct {
	Type            string `json:"Type,omitempty"`
	IntervalTicks   *int64 `json:"IntervalTicks,omitempty"`
	TimeOfDayTicks  *int64 `json:"TimeOfDayTicks,omitempty"`
	MaxRuntimeTicks *int64 `json:"MaxRuntimeTicks,omitempty"`
	DayOfWeek       *int   `json:"DayOfWeek,omitempty"`
}

// TaskResult matches Jellyfin.Model.Tasks.TaskResult.
type TaskResult struct {
	Key              string  `json:"Key,omitempty"`
	Name             string  `json:"Name,omitempty"`
	StartTimeUtc     string  `json:"StartTimeUtc"`
	EndTimeUtc       string  `json:"EndTimeUtc"`
	Status           string  `json:"Status"`
	ErrorMessage     *string `json:"ErrorMessage,omitempty"`
	LongErrorMessage *string `json:"LongErrorMessage,omitempty"`
	Id               *string `json:"Id,omitempty"`
}

// TaskInfo matches Jellyfin.Model.Tasks.TaskInfo.
type TaskInfo struct {
	Name                      string            `json:"Name,omitempty"`
	State                     string            `json:"State"`
	Id                        string            `json:"Id"`
	Key                       string            `json:"Key,omitempty"`
	Description               string            `json:"Description,omitempty"`
	Category                  string            `json:"Category,omitempty"`
	IsHidden                  bool              `json:"IsHidden"`
	CurrentProgressPercentage *float64          `json:"CurrentProgressPercentage,omitempty"`
	LastExecutionResult       *TaskResult       `json:"LastExecutionResult,omitempty"`
	Triggers                  []TaskTriggerInfo `json:"Triggers,omitempty"`
}

// EndPointInfo matches Jellyfin.Model.System.EndPointInfo.
type EndPointInfo struct {
	IsLocal     bool `json:"IsLocal"`
	IsInNetwork bool `json:"IsInNetwork"`
}

// UtcTimeResponse matches Jellyfin.Model.System.UtcTimeResponse.
type UtcTimeResponse struct {
	RequestReceptionTime     string `json:"RequestReceptionTime"`
	ResponseTransmissionTime string `json:"ResponseTransmissionTime"`
}

// --- Default provider identifiers (supported by checked-in evidence) ---

const (
	defaultAuthProviderID    = "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider"
	defaultAuthProviderName  = "Default"
	defaultResetProviderID   = "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider"
	defaultResetProviderName = "Default"
)

// libraryScanTaskID is the deterministic ID for the single virtual library-scan task.
func libraryScanTaskID() string {
	return store.DeterministicID("task:library-scan")
}

// --- Auth provider handlers ---

// handleAuthProvidersP14b serves GET /Auth/Providers. Returns the configured
// authentication providers as NameIdPair entries. Tektifin supports only the
// default provider; no outbound calls are made.
func (h *Handler) handleAuthProvidersP14b(w http.ResponseWriter, r *http.Request) {
	id := defaultAuthProviderID
	writeJSON(w, http.StatusOK, []NameIdPair{{
		Name: defaultAuthProviderName,
		Id:   &id,
	}})
}

// handlePasswordResetProvidersP14b serves GET /Auth/PasswordResetProviders.
// Returns the configured password reset providers. Tektifin supports only the
// default provider.
func (h *Handler) handlePasswordResetProvidersP14b(w http.ResponseWriter, r *http.Request) {
	id := defaultResetProviderID
	writeJSON(w, http.StatusOK, []NameIdPair{{
		Name: defaultResetProviderName,
		Id:   &id,
	}})
}

// --- Scheduled task handlers ---

// buildLibraryScanTaskInfo constructs the full TaskInfo for the virtual
// library-scan task from the real scanner state. It includes
// CurrentProgressPercentage and LastExecutionResult when the scanner supports
// them, plus isHidden/isEnabled filter fields.
func (h *Handler) buildLibraryScanTaskInfo() TaskInfo {
	state := "Idle"
	var progress *float64
	var lastResult *TaskResult

	if h.scanner != nil {
		status := h.scanner.Status()
		if status.Running {
			state = "Running"
			// Compute progress from scanned/probed files if available.
			// The scanner does not expose a total count, so we omit
			// CurrentProgressPercentage rather than inventing a value.
		} else if status.FinishedAt.Unix() > 0 {
			// Last scan completed; build a truthful TaskResult.
			statusStr := "Completed"
			if status.LastError != "" {
				statusStr = "Failed"
			}
			lastResult = &TaskResult{
				Key:          "RefreshLibrary",
				Name:         "Scan Media Library",
				StartTimeUtc: status.StartedAt.UTC().Format("2006-01-02T15:04:05.0000000Z"),
				EndTimeUtc:   status.FinishedAt.UTC().Format("2006-01-02T15:04:05.0000000Z"),
				Status:       statusStr,
			}
			if status.LastError != "" {
				lastResult.ErrorMessage = &status.LastError
			}
		}
	}

	triggers := []TaskTriggerInfo{{
		Type:          "IntervalTrigger",
		IntervalTicks: int64Ptr(int64(h.cfg.ScanIntervalMin) * 60 * 10_000_000),
	}}

	// Try to load persisted triggers from the store.
	if h.store != nil {
		if saved, err := h.store.GetTaskTriggersP14b(libraryScanTaskID()); err == nil && len(saved) > 0 {
			triggers = make([]TaskTriggerInfo, 0, len(saved))
			for _, st := range saved {
				triggers = append(triggers, TaskTriggerInfo{
					Type:            st.Type,
					IntervalTicks:   st.IntervalTicks,
					TimeOfDayTicks:  st.TimeOfDayTicks,
					MaxRuntimeTicks: st.MaxRuntimeTicks,
					DayOfWeek:       st.DayOfWeek,
				})
			}
		}
	}

	return TaskInfo{
		Name:        "Scan Media Library",
		State:       state,
		Id:          libraryScanTaskID(),
		Key:         "RefreshLibrary",
		Description: "Scans all libraries for new and updated media.",
		Category:    "Library",
		IsHidden:    false,
		Triggers:    triggers,
		// CurrentProgressPercentage and LastExecutionResult are omitted when
		// the scanner cannot provide truthful values (no total file count).
		CurrentProgressPercentage: progress,
		LastExecutionResult:       lastResult,
	}
}

func int64Ptr(v int64) *int64 { return &v }

// handleScheduledTasksListP14b serves GET /ScheduledTasks. Supports isHidden
// and isEnabled query filters. Returns the full TaskInfo from real scanner state.
func (h *Handler) handleScheduledTasksListP14b(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	isHidden := queryTriBool(r.URL.Query(), "isHidden", "IsHidden")
	isEnabled := queryTriBool(r.URL.Query(), "isEnabled", "IsEnabled")

	task := h.buildLibraryScanTaskInfo()
	// The single virtual scan task is never hidden and always enabled.
	if isHidden != nil && task.IsHidden != *isHidden {
		writeJSON(w, http.StatusOK, []TaskInfo{})
		return
	}
	if isEnabled != nil && !*isEnabled {
		writeJSON(w, http.StatusOK, []TaskInfo{})
		return
	}
	writeJSON(w, http.StatusOK, []TaskInfo{task})
}

// handleScheduledTaskGetP14b serves GET /ScheduledTasks/{taskId}.
func (h *Handler) handleScheduledTaskGetP14b(w http.ResponseWriter, r *http.Request, taskID string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	taskID = store.NormalizeID(taskID)
	if taskID != libraryScanTaskID() {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	writeJSON(w, http.StatusOK, h.buildLibraryScanTaskInfo())
}

// handleScheduledTaskStartP14b serves POST /ScheduledTasks/Running/{taskId}.
// Reuses metadata.Scanner.TriggerAsync; returns 404 for unknown tasks.
func (h *Handler) handleScheduledTaskStartP14b(w http.ResponseWriter, r *http.Request, taskID string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	taskID = store.NormalizeID(taskID)
	if taskID != libraryScanTaskID() {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if h.scanner != nil {
		h.scanner.TriggerAsync(false)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleScheduledTaskStopP14b serves DELETE /ScheduledTasks/Running/{taskId}.
// The scanner does not support cancellation; this is a truthful no-op that
// returns 204 without claiming to stop the scan.
func (h *Handler) handleScheduledTaskStopP14b(w http.ResponseWriter, r *http.Request, taskID string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	taskID = store.NormalizeID(taskID)
	if taskID != libraryScanTaskID() {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// The scanner has no cancellation API. Return 204 without claiming to stop.
	w.WriteHeader(http.StatusNoContent)
}

// handleScheduledTaskTriggersP14b serves POST /ScheduledTasks/{taskId}/Triggers.
// Accepts an array of TaskTriggerInfo, validates the body (<=16 KiB), and
// persists the triggers in the slice-owned store table.
func (h *Handler) handleScheduledTaskTriggersP14b(w http.ResponseWriter, r *http.Request, taskID string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	taskID = store.NormalizeID(taskID)
	if taskID != libraryScanTaskID() {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}

	var triggers []TaskTriggerInfo
	dec := json.NewDecoder(io.LimitReader(r.Body, 16*1024))
	if err := dec.Decode(&triggers); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	// Validate trigger bodies: Type must be a known trigger type.
	for _, tr := range triggers {
		if tr.Type == "" {
			writeWireValidationProblem(w, "Type", "The Type field is required.")
			return
		}
		switch tr.Type {
		case "IntervalTrigger", "DailyTrigger", "WeeklyTrigger":
			// known types
		default:
			writeWireValidationProblem(w, "Type", "The Type field is invalid.")
			return
		}
	}

	// Convert to store type and persist.
	stored := make([]store.TaskTrigger, 0, len(triggers))
	for _, tr := range triggers {
		stored = append(stored, store.TaskTrigger{
			Type:            tr.Type,
			IntervalTicks:   tr.IntervalTicks,
			TimeOfDayTicks:  tr.TimeOfDayTicks,
			MaxRuntimeTicks: tr.MaxRuntimeTicks,
			DayOfWeek:       tr.DayOfWeek,
		})
	}
	if h.store != nil {
		if err := h.store.SetTaskTriggersP14b(taskID, stored); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- System handlers ---

// handleSystemEndpointP14b serves GET /System/Endpoint. Derives IsLocal and
// IsInNetwork from the existing trusted-proxy and LAN CIDR logic.
func (h *Handler) handleSystemEndpointP14b(w http.ResponseWriter, r *http.Request) {
	clientIP := h.clientIP(r)
	isLocal := isLocalNetworkIP(clientIP)
	isInNetwork := h.onLAN(r)
	writeJSON(w, http.StatusOK, EndPointInfo{
		IsLocal:     isLocal,
		IsInNetwork: isInNetwork,
	})
}

// handleGetUtcTimeP14b serves GET /GetUtcTime. Returns the schema-matching
// UTC time response with request reception and response transmission times.
func (h *Handler) handleGetUtcTimeP14b(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	writeJSON(w, http.StatusOK, UtcTimeResponse{
		RequestReceptionTime:     now.Format("2006-01-02T15:04:05.0000000Z"),
		ResponseTransmissionTime: now.Format("2006-01-02T15:04:05.0000000Z"),
	})
}
