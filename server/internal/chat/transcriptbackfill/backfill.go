// Package transcriptbackfill seals existing chat messages into encrypted
// transcripts, a chunk at a time, on staff request.
//
// Shadow mode seals every message written after a project enters it, but not
// the messages it already had. A run covers a list of organizations: it cuts
// their projects in shadow mode into slices, then passes every slice, a fixed
// number of chunks at once and one transaction per chunk. How long a run takes
// depends on how many messages it covers, not on how many organizations or
// projects hold them.
//
// The run's State lives in the workflow that advances it
// (background.ChatTranscriptBackfillWorkflow); this package holds that state
// and the two steps that touch the database. A chunk names its organization
// and its project in every query.
package transcriptbackfill

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

const (
	// ChunkSize is the most messages one chunk passes, in one transaction.
	ChunkSize = transcriptstore.MaxBackfillPage

	// Concurrency is how many chunks a run seals at once, whatever it covers.
	Concurrency = 4

	// speedLimitReadTimeout bounds one read of the speed limit. The chunk is
	// committed by then and its activity has 3 minutes in all, so a Redis that
	// hangs must not use them up waiting. A healthy read takes about a
	// millisecond.
	speedLimitReadTimeout = 2 * time.Second

	// speedLimitRecheck is the longest a chunk waits for the speed limit
	// before it reads the limit again, so a change applies within seconds
	// even to a chunk in the middle of its wait. A run reads it at most
	// Concurrency times in that interval.
	speedLimitRecheck = 5 * time.Second

	// sliceMessages is the most messages one slice holds. The chunks of a
	// slice follow each other, so a project larger than this is sealed from
	// several places at once. It is large enough to keep the list short.
	sliceMessages = 100 * ChunkSize
)

var (
	// ErrActive means a run is unfinished, so no other can start.
	ErrActive = errors.New("a chat transcript backfill is unfinished")

	// ErrNotFound means there is no run to act on.
	ErrNotFound = errors.New("chat transcript backfill not found")
)

// Status is where a run is.
type Status string

const (
	// StatusRunning means the run is planning or sealing.
	StatusRunning Status = "running"

	// StatusPausing means a pause waits for the chunks in progress.
	StatusPausing Status = "pausing"

	// StatusPaused means the run stopped between chunks: staff paused it, or
	// steps kept failing and LastError says why. It can be resumed.
	StatusPaused Status = "paused"

	// StatusStopping means staff ended the run, which waits for the chunks in
	// progress.
	StatusStopping Status = "stopping"

	// StatusCompleted means the run passed every message it covers.
	StatusCompleted Status = "completed"

	// StatusStopped means the run ended before it completed. Another can
	// start.
	StatusStopped Status = "stopped"

	// StatusUnreachable means no worker answered for the run's state.
	StatusUnreachable Status = "unreachable"
)

// Organization is one organization of a run.
type Organization struct {
	// ID is the organization.
	ID string `json:"id"`

	// Messages is how many messages the run covers in it.
	Messages int64 `json:"m,omitzero"`

	// Passed is how many of them the run has passed.
	Passed int64 `json:"p,omitzero"`

	// Unsealable is how many of those it could not seal.
	Unsealable int64 `json:"u,omitzero"`

	// SkippedProjects is how many of its projects the run leaves out, because
	// they are not in shadow mode.
	SkippedProjects int `json:"s,omitzero"`
}

// SliceStatus is where a slice is.
type SliceStatus string

const (
	// SliceWaiting means the slice waits for its next chunk.
	SliceWaiting SliceStatus = ""

	// SliceWorking means a chunk of the slice is in progress.
	SliceWorking SliceStatus = "working"

	// SliceFailed means a chunk of the slice kept failing. The run passes the
	// other organizations first, then the other slices of this one.
	SliceFailed SliceStatus = "failed"
)

// Slice is a range of one project's messages that the run has not finished.
type Slice struct {
	// Organization is the index of its organization in State.Organizations.
	Organization int `json:"o,omitzero"`

	// ProjectID is the project.
	ProjectID uuid.UUID `json:"i"`

	// After is the cursor: the last message passed.
	After uuid.UUID `json:"a,omitzero"`

	// Until is the last message of the slice, or the zero ID when the slice
	// ends with the project.
	Until uuid.UUID `json:"l,omitzero"`

	// Left is how many messages are left in the slice.
	Left int64 `json:"n,omitzero"`

	// Status is where the slice is.
	Status SliceStatus `json:"t,omitzero"`

	// Halvings is how often its next chunk is halved, see Limit.
	Halvings int `json:"h,omitzero"`
}

// Limit is the most messages the next chunk of the slice passes. A failure
// halves it and a success doubles it again, so messages too large to seal
// ChunkSize at a time before a timeout still pass.
func (s *Slice) Limit() int32 {
	return max(int32(ChunkSize)>>s.Halvings, 1)
}

// chunks is how many chunks the slice still needs.
func (s *Slice) chunks() int64 {
	return (s.Left + ChunkSize - 1) / ChunkSize
}

// State is everything a run knows about itself. The workflow carries it from
// one execution to the next, so it must stay well under Temporal's 2 MiB limit
// with every organization in it. That is why the two lists have short keys.
type State struct {
	// RequestedBy is the email of the staff member who started the run.
	RequestedBy string

	// Status is where the run is.
	Status Status

	// StartedAt is when the run started.
	StartedAt time.Time

	// PausedAt is when the run last paused. Zero while it is not paused.
	PausedAt time.Time

	// PausedBy is the email of the staff member who paused the run. Empty
	// when failing steps paused it.
	PausedBy string

	// FinishedAt is when the run completed or was stopped.
	FinishedAt time.Time

	// LastError is why the last failing step failed, until staff resume.
	LastError string

	// Unplanned are the organizations the run has not looked at yet.
	Unplanned []string

	// Organizations are those it has, most messages first once Planned.
	Organizations []Organization

	// Slices are the slices the run has not finished, in the order it passes
	// them.
	Slices []*Slice

	// Total is how many messages the run covers. Live messages arrive
	// meanwhile, so Passed can exceed it.
	Total int64

	// Passed, Sealed and Unsealable add up transcriptstore.BackfillPage.
	Passed     int64
	Sealed     int64
	Unsealable int64

	// Chunks is how many chunks the run has passed.
	Chunks int64

	// FailuresInARow is how many failures SetAside counted since the last chunk
	// that did not fail.
	FailuresInARow int

	// Active is the time spent sealing, pauses left out.
	Active time.Duration

	// activeSince is when Active was last brought up to date.
	activeSince time.Time
}

// NewState returns the state of a run that has not planned yet.
func NewState(organizationIDs []string, requestedBy string) State {
	return State{
		RequestedBy:    requestedBy,
		Status:         StatusRunning,
		StartedAt:      time.Time{},
		PausedAt:       time.Time{},
		PausedBy:       "",
		FinishedAt:     time.Time{},
		LastError:      "",
		Unplanned:      organizationIDs,
		Organizations:  nil,
		Slices:         nil,
		Total:          0,
		Passed:         0,
		Sealed:         0,
		Unsealable:     0,
		Chunks:         0,
		FailuresInARow: 0,
		Active:         0,
		activeSince:    time.Time{},
	}
}

// Action is what a Control asks of a run.
type Action string

const (
	// ActionPause stops the run between chunks until it is resumed.
	ActionPause Action = "pause"

	// ActionResume continues a paused run and tries its failed slices again.
	ActionResume Action = "resume"

	// ActionStop ends the run between chunks.
	ActionStop Action = "stop"
)

// Control is a staff member's request to a run in progress.
type Control struct {
	// Action is what to do.
	Action Action

	// By is the email of the staff member.
	By string
}

// Apply records a control. One that does not fit the status, such as a second
// pause, changes nothing.
func (s *State) Apply(c Control) {
	paused := s.Status == StatusPausing || s.Status == StatusPaused
	if c.Action == ActionPause && s.Status == StatusRunning {
		s.Status = StatusPausing
		s.PausedBy = c.By
		return
	}
	if c.Action == ActionStop && (paused || s.Status == StatusRunning) {
		s.Status = StatusStopping
		return
	}
	if c.Action != ActionResume || !paused {
		return
	}

	s.Status = StatusRunning
	s.PausedAt = time.Time{}
	s.PausedBy = ""
	s.LastError = ""
	s.FailuresInARow = 0
	for _, slice := range s.Slices {
		if slice.Status == SliceFailed {
			slice.Status = SliceWaiting
		}
	}
}

// PauseFor asks for a pause because steps kept failing. It leaves a pause or a
// stop that staff already asked for as it is.
func (s *State) PauseFor(reason string) {
	if s.Status != StatusRunning {
		return
	}
	s.Status = StatusPausing
	s.LastError = reason
}

// Planned reports whether the run knows everything it covers.
func (s *State) Planned() bool {
	return len(s.Unplanned) == 0
}

// Done reports whether the run has passed every message it covers.
func (s *State) Done() bool {
	return s.Planned() && len(s.Slices) == 0
}

// Plan is what a run covers in some of its organizations. Slices name their
// organization by its index in Organizations.
type Plan struct {
	Organizations []Organization
	Slices        []*Slice
}

// ApplyPlan adds the plan for the next organizations in Unplanned. Once the
// last one is in, the run puts the organizations with the most messages first,
// so the many small ones fill the gaps at the end.
func (s *State) ApplyPlan(plan Plan) {
	first := len(s.Organizations)
	s.Organizations = append(s.Organizations, plan.Organizations...)
	for _, slice := range plan.Slices {
		slice.Organization += first
		s.Slices = append(s.Slices, slice)
		s.Total += slice.Left
	}
	s.Unplanned = s.Unplanned[len(plan.Organizations):]
	if !s.Planned() {
		return
	}

	slices.SortStableFunc(s.Slices, func(a, b *Slice) int {
		return cmp.Or(
			cmp.Compare(s.Organizations[b.Organization].Messages, s.Organizations[a.Organization].Messages),
			cmp.Compare(a.Organization, b.Organization),
		)
	})
}

// StartClock starts counting Active.
func (s *State) StartClock(now time.Time) {
	s.activeSince = now
}

// Take hands out the next slice to seal a chunk of. It returns nil when none
// waits, or when the run is not running.
func (s *State) Take() *Slice {
	slice, _ := s.next()
	if slice != nil {
		slice.Status = SliceWorking
	}
	return slice
}

// next is the slice Take hands out, and whether its organization has no failed
// slice. Those organizations go first, so one that keeps failing holds up no
// other. The rest of a failing one comes after, since the trouble may be in one
// slice of it.
func (s *State) next() (slice *Slice, healthy bool) {
	if s.Status != StatusRunning {
		return nil, false
	}
	failing := make([]bool, len(s.Organizations))
	for _, slice := range s.Slices {
		if slice.Status == SliceFailed {
			failing[slice.Organization] = true
		}
	}
	var fallback *Slice
	for _, slice := range s.Slices {
		if slice.Status != SliceWaiting {
			continue
		}
		if !failing[slice.Organization] {
			return slice, true
		}
		if fallback == nil {
			fallback = slice
		}
	}
	return fallback, false
}

// Idle reports whether no chunk is in progress. Until then a slice can come back
// and a resume can arrive, so a lane without a slice has something to wait for.
func (s *State) Idle() bool {
	return !slices.ContainsFunc(s.Slices, func(slice *Slice) bool { return slice.Status == SliceWorking })
}

// Ready reports whether Take would hand out a slice.
func (s *State) Ready() bool {
	slice, _ := s.next()
	return slice != nil
}

// Advance records a chunk of the slice, moves its cursor and puts it back, or
// drops it when the chunk was its last.
func (s *State) Advance(slice *Slice, page transcriptstore.BackfillPage, now time.Time) {
	s.Passed += int64(page.Passed)
	s.Sealed += int64(page.Sealed)
	s.Unsealable += int64(page.Unsealable)
	s.Chunks++
	s.FailuresInARow = 0
	s.Active += now.Sub(s.activeSince)
	s.activeSince = now

	organization := &s.Organizations[slice.Organization]
	organization.Passed += int64(page.Passed)
	organization.Unsealable += int64(page.Unsealable)

	slice.After = page.After
	slice.Left = max(slice.Left-int64(page.Passed), 0)
	slice.Status = SliceWaiting
	slice.Halvings = max(slice.Halvings-1, 0)
	if !page.More {
		s.drop(slice)
	}
}

// Halve makes the next chunk of a slice half as large, because one failed. It
// keeps the size through a pause, so a resume goes on from there.
func (s *State) Halve(slice *Slice) {
	if slice.Limit() > 1 {
		slice.Halvings++
	}
}

// Return puts back a slice whose chunk was not sealed.
func (s *State) Return(slice *Slice) {
	slice.Status = SliceWaiting
}

// SetAside marks a slice whose chunk kept failing, so the run passes the others
// first. When as many failures in a row count as the run seals at once, the
// trouble is not in one place, and the run pauses. Every lane can be in the same
// organization when it fails, so while a healthy one waits, only the first
// failure of an organization counts.
func (s *State) SetAside(slice *Slice, reason string) {
	again := slices.ContainsFunc(s.Slices, func(other *Slice) bool {
		return other.Organization == slice.Organization && other.Status == SliceFailed
	})
	slice.Status = SliceFailed
	s.LastError = reason
	if _, healthy := s.next(); again && healthy {
		return
	}
	s.FailuresInARow++
	if s.FailuresInARow >= Concurrency {
		s.PauseFor(reason)
	}
}

// Skip drops a slice whose project left shadow mode, which no retry can seal.
func (s *State) Skip(slice *Slice) {
	s.Total -= slice.Left
	organization := &s.Organizations[slice.Organization]
	organization.Messages -= slice.Left
	others := slices.ContainsFunc(s.Slices, func(other *Slice) bool { return other != slice && other.ProjectID == slice.ProjectID })
	if !others {
		organization.SkippedProjects++
	}
	s.drop(slice)
}

func (s *State) drop(slice *Slice) {
	s.Slices = slices.DeleteFunc(s.Slices, func(other *Slice) bool { return other == slice })
}

// ChunksLeft is how many chunks the run still needs.
func (s *State) ChunksLeft() int64 {
	var left int64
	for _, slice := range s.Slices {
		left += slice.chunks()
	}
	return left
}

// Rate is how many messages a second the run passes, all chunks at once
// together. Zero before the first chunk.
func (s *State) Rate() float64 {
	if s.Active <= 0 {
		return 0
	}
	return float64(s.Passed) / s.Active.Seconds()
}

// Remaining estimates the time left: the chunks left, at the pace of those
// passed. It is false when there is nothing to estimate from or nothing left.
func (s *State) Remaining() (time.Duration, bool) {
	if s.Chunks == 0 || !s.Planned() || s.Status == StatusCompleted || s.Status == StatusStopped {
		return 0, false
	}
	return time.Duration(float64(s.Active) / float64(s.Chunks) * float64(s.ChunksLeft())), true
}

// OrganizationStatus is where a run is with one organization.
type OrganizationStatus string

const (
	// OrganizationWaiting means no chunk of it was passed yet.
	OrganizationWaiting OrganizationStatus = "waiting"

	// OrganizationSealing means some of its chunks were passed.
	OrganizationSealing OrganizationStatus = "sealing"

	// OrganizationFailed means a slice of it kept failing.
	OrganizationFailed OrganizationStatus = "failed"

	// OrganizationDone means the run passed every message it covers.
	OrganizationDone OrganizationStatus = "done"

	// OrganizationSkipped means none of its projects is in shadow mode.
	OrganizationSkipped OrganizationStatus = "skipped"
)

// OrganizationStatuses is the status of each of State.Organizations, in order.
func (s *State) OrganizationStatuses() []OrganizationStatus {
	statuses := make([]OrganizationStatus, len(s.Organizations))
	for i, organization := range s.Organizations {
		statuses[i] = OrganizationDone
		if organization.Messages == 0 && organization.SkippedProjects > 0 {
			statuses[i] = OrganizationSkipped
		}
	}
	for _, slice := range s.Slices {
		status := &statuses[slice.Organization]
		started := slice.Status == SliceWorking || s.Organizations[slice.Organization].Passed > 0
		switch {
		case slice.Status == SliceFailed:
			*status = OrganizationFailed
		case *status == OrganizationFailed || *status == OrganizationSealing:
		case started:
			*status = OrganizationSealing
		default:
			*status = OrganizationWaiting
		}
	}
	return statuses
}

// Transcripts is the part of transcriptstore.Transcripts a run uses.
type Transcripts interface {
	// CurrentMode reads the project's mode from the database.
	CurrentMode(ctx context.Context, db transcriptstore.DBTX, projectID uuid.UUID) (transcriptstore.Mode, error)

	// BackfillSlices cuts the project's messages into slices.
	BackfillSlices(ctx context.Context, organizationID string, projectID uuid.UUID, size int64) ([]transcriptstore.BackfillSlice, error)

	// Backfill seals the next page of the project's messages.
	Backfill(ctx context.Context, organizationID string, projectID, after, until uuid.UUID, limit int32) (transcriptstore.BackfillPage, error)
}

// Sealer runs the steps of a run that touch the database. It logs and traces
// each one with the organization, project and messages it covers, so a chunk
// that fails can be found again. It never logs content.
type Sealer struct {
	logger      *slog.Logger
	tracer      trace.Tracer
	db          *pgxpool.Pool
	transcripts Transcripts

	// speedLimit gives the most messages a run seals a second. Seal reads it
	// again every speedLimitRecheck while it waits, so a change applies
	// within seconds.
	speedLimit SpeedLimitReader

	// lastSpeedLimit is the last speed limit read, zero before the first.
	// Chunks run at once, so it is atomic.
	lastSpeedLimit atomic.Int64
}

// NewSealer returns a Sealer.
func NewSealer(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, transcripts Transcripts, speedLimit SpeedLimitReader) *Sealer {
	return &Sealer{
		logger:         logger.With(attr.SlogComponent("transcriptbackfill")),
		tracer:         tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"),
		db:             db,
		transcripts:    transcripts,
		speedLimit:     speedLimit,
		lastSpeedLimit: atomic.Int64{},
	}
}

// startSpan starts a step's span in a trace of its own, linked to the run's. A
// trace is kept or dropped as a whole, so in the run's trace one decision would
// keep every chunk of a run or none. The caller ends the span.
func (s *Sealer) startSpan(ctx context.Context, name string, attributes ...attribute.KeyValue) (context.Context, trace.Span) {
	return s.tracer.Start(ctx, name, trace.WithNewRoot(), trace.WithLinks(trace.LinkFromContext(ctx)), trace.WithAttributes(attributes...)) //nolint:spancheck // the caller ends the span.
}

// Plan cuts the projects in shadow mode of each organization into slices. A
// project in plaintext mode is skipped: its writes do not keep a transcript
// sealed now current. One in encrypted mode is skipped too, since it got there
// only once every message had a transcript.
func (s *Sealer) Plan(ctx context.Context, organizationIDs []string) (Plan, error) {
	plan := Plan{Organizations: make([]Organization, 0, len(organizationIDs)), Slices: []*Slice{}}
	for i, organizationID := range organizationIDs {
		organization, slices, err := s.planOrganization(ctx, organizationID)
		if err != nil {
			return Plan{}, err
		}
		for _, slice := range slices {
			slice.Organization = i
		}
		plan.Organizations = append(plan.Organizations, organization)
		plan.Slices = append(plan.Slices, slices...)
	}
	return plan, nil
}

func (s *Sealer) planOrganization(ctx context.Context, organizationID string) (Organization, []*Slice, error) {
	ctx, span := s.startSpan(ctx, "transcriptbackfill.planOrganization", attr.OrganizationID(organizationID))
	defer span.End()
	logger := s.logger.With(attr.SlogOrganizationID(organizationID))

	organization, planned, err := s.sliceOrganization(ctx, organizationID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		logger.WarnContext(ctx, "chat transcript backfill could not plan an organization", attr.SlogError(err))
		return Organization{}, nil, err
	}

	span.SetAttributes(
		attr.TranscriptBackfillTotalMessages(organization.Messages),
		attr.TranscriptBackfillSlices(len(planned)),
		attr.TranscriptBackfillSkippedProjects(organization.SkippedProjects),
	)
	logger.InfoContext(ctx, "chat transcript backfill planned an organization",
		attr.SlogTranscriptBackfillTotalMessages(organization.Messages),
		attr.SlogTranscriptBackfillSlices(len(planned)),
		attr.SlogTranscriptBackfillSkippedProjects(organization.SkippedProjects),
	)
	return organization, planned, nil
}

// sliceOrganization cuts the organization's projects in shadow mode into slices.
func (s *Sealer) sliceOrganization(ctx context.Context, organizationID string) (Organization, []*Slice, error) {
	projects, err := projectsrepo.New(s.db).ListProjectsByOrganization(ctx, organizationID)
	if err != nil {
		return Organization{}, nil, fmt.Errorf("list organization projects: %w", err)
	}

	organization := Organization{ID: organizationID, Messages: 0, Passed: 0, Unsealable: 0, SkippedProjects: 0}
	var planned []*Slice
	for _, project := range projects {
		mode, err := s.transcripts.CurrentMode(ctx, s.db, project.ID)
		if err != nil {
			return Organization{}, nil, fmt.Errorf("read transcript mode of project %s: %w", project.ID, err)
		}
		if mode != transcriptstore.ModeShadow {
			organization.SkippedProjects++
			continue
		}

		cut, err := s.transcripts.BackfillSlices(ctx, organizationID, project.ID, sliceMessages)
		if err != nil {
			return Organization{}, nil, fmt.Errorf("cut messages of project %s into slices: %w", project.ID, err)
		}
		for _, slice := range cut {
			organization.Messages += slice.Messages
			planned = append(planned, &Slice{Organization: 0, ProjectID: project.ID, After: slice.After, Until: slice.Until, Left: slice.Messages, Status: SliceWaiting, Halvings: 0})
		}
	}
	return organization, planned, nil
}

// Chunk names the next chunk of a slice.
type Chunk struct {
	OrganizationID string
	ProjectID      uuid.UUID
	After          uuid.UUID
	Until          uuid.UUID

	// Limit is the most messages it passes.
	Limit int32
}

// Seal seals the chunk, then waits until it has taken as long as the speed
// limit asks for. It reads the limit again every speedLimitRecheck while it
// waits, so a change made meanwhile shortens or lengthens the wait.
func (s *Sealer) Seal(ctx context.Context, chunk Chunk) (transcriptstore.BackfillPage, error) {
	started := time.Now()
	page, err := s.seal(ctx, chunk)
	if err != nil {
		return transcriptstore.BackfillPage{}, err
	}

	for {
		wait := pace(page.Sealed, s.messagesPerSecond(ctx, chunk)) - time.Since(started)
		if wait <= 0 {
			return page, nil
		}
		// The chunk is committed, so a worker that shuts down ends the wait
		// and still reports it.
		select {
		case <-time.After(min(wait, speedLimitRecheck)):
		case <-ctx.Done():
			return page, nil
		}
	}
}

// messagesPerSecond is the speed limit in force. A chunk is already committed
// when it is read, so a limit that cannot be read in speedLimitReadTimeout does
// not fail the chunk: the last limit read stays in force, capped at the
// default. The cap matters because staff may have saved a slowdown this
// worker cannot see, so it never runs faster than the measured safe rate
// while blind.
func (s *Sealer) messagesPerSecond(ctx context.Context, chunk Chunk) int {
	readCtx, cancel := context.WithTimeout(ctx, speedLimitReadTimeout)
	defer cancel()

	limit, err := s.speedLimit.Get(readCtx)
	if err == nil {
		s.lastSpeedLimit.Store(int64(limit))
		return limit
	}

	fallback := min(cmp.Or(int(s.lastSpeedLimit.Load()), DefaultMessagesPerSecond), DefaultMessagesPerSecond)
	s.logger.WarnContext(ctx, "chat transcript backfill could not read its speed limit; keeping the last one, at most the default",
		attr.SlogError(err),
		attr.SlogOrganizationID(chunk.OrganizationID),
		attr.SlogProjectID(chunk.ProjectID.String()),
		attr.SlogTranscriptBackfillMaxMessagesPerSecond(fallback),
	)
	return fallback
}

// pace is the least time a chunk that sealed this many messages may take, when
// Concurrency chunks run at once and all of them together seal at most
// messagesPerSecond.
func pace(sealed, messagesPerSecond int) time.Duration {
	return time.Duration(sealed) * Concurrency * time.Second / time.Duration(messagesPerSecond)
}

func (s *Sealer) seal(ctx context.Context, chunk Chunk) (transcriptstore.BackfillPage, error) {
	ctx, span := s.startSpan(ctx, "transcriptbackfill.Seal",
		attr.OrganizationID(chunk.OrganizationID),
		attr.ProjectID(chunk.ProjectID.String()),
		attr.TranscriptBackfillAfterMessageID(chunk.After.String()),
		attr.TranscriptBackfillUntilMessageID(chunk.Until.String()),
		attr.TranscriptBackfillChunkLimit(chunk.Limit),
	)
	defer span.End()
	started := time.Now()
	logger := s.logger.With(
		attr.SlogOrganizationID(chunk.OrganizationID),
		attr.SlogProjectID(chunk.ProjectID.String()),
		attr.SlogTranscriptBackfillAfterMessageID(chunk.After.String()),
		attr.SlogTranscriptBackfillUntilMessageID(chunk.Until.String()),
		attr.SlogTranscriptBackfillChunkLimit(chunk.Limit),
	)

	page, err := s.transcripts.Backfill(ctx, chunk.OrganizationID, chunk.ProjectID, chunk.After, chunk.Until, chunk.Limit)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		logger.WarnContext(ctx, "chat transcript backfill could not seal a chunk", attr.SlogError(err), attr.SlogTranscriptBackfillDuration(time.Since(started)))
		return transcriptstore.BackfillPage{}, fmt.Errorf("seal chat transcript chunk: %w", err)
	}

	span.SetAttributes(
		attr.TranscriptBackfillPassedMessages(int64(page.Passed)),
		attr.TranscriptBackfillSealedMessages(int64(page.Sealed)),
		attr.TranscriptBackfillUnsealableMessages(int64(page.Unsealable)),
	)
	logger = logger.With(
		attr.SlogTranscriptBackfillPassedMessages(int64(page.Passed)),
		attr.SlogTranscriptBackfillSealedMessages(int64(page.Sealed)),
		attr.SlogTranscriptBackfillUnsealableMessages(int64(page.Unsealable)),
		attr.SlogTranscriptBackfillDuration(time.Since(started)),
	)
	if page.Unsealable > 0 {
		logger.WarnContext(ctx, "chat transcript backfill passed messages it cannot seal: their chat is in another project")
		return page, nil
	}
	logger.InfoContext(ctx, "chat transcript backfill sealed a chunk")
	return page, nil
}
