package ctxengine

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// ManagerConfig configures a SessionManager.
type ManagerConfig struct {
	SessionID      string
	Policy         CompactionPolicy
	Store          ArtifactStore         // optional; defaults to NewArtifactStore(WithStoreSummarizer(Summarizer))
	Ledger         telemetry.JSONLWriter // optional; defaults to telemetry.NewLedger()
	Summarizer     Summarizer            // nil => deterministic offline compactor; must be nil when Store is supplied
	Seed           int64                 // deterministic seed used as given (including 0 and negative values)
	UseWallClock   bool                  // false => deterministic offline simulated latency
	ActiveGoals    []string              // optional pinned active goals
	OpenInvariants []string              // optional pinned open invariants
}

type windowEntry struct {
	turnIndex int
	role      string
	kind      string
	content   string
	tokens    int64
	isRef     bool
	ref       ArtifactRef
}

type pinnedState struct {
	systemPrompt   string
	constraints    []Constraint
	activeGoals    []string
	openInvariants []string
}

func clonePinnedState(p pinnedState) pinnedState {
	out := pinnedState{
		systemPrompt: p.systemPrompt,
	}
	if len(p.constraints) > 0 {
		out.constraints = make([]Constraint, len(p.constraints))
		copy(out.constraints, p.constraints)
	}
	if len(p.activeGoals) > 0 {
		out.activeGoals = make([]string, len(p.activeGoals))
		copy(out.activeGoals, p.activeGoals)
	}
	if len(p.openInvariants) > 0 {
		out.openInvariants = make([]string, len(p.openInvariants))
		copy(out.openInvariants, p.openInvariants)
	}
	return out
}

func (p pinnedState) tokens() int64 {
	total := telemetry.EstimateTokens(p.systemPrompt)
	for _, c := range p.constraints {
		total += telemetry.EstimateTokens(c.Text)
	}
	for _, g := range p.activeGoals {
		total += telemetry.EstimateTokens(g)
	}
	for _, inv := range p.openInvariants {
		total += telemetry.EstimateTokens(inv)
	}
	return total
}

func (p pinnedState) messages() []Message {
	n := len(p.constraints) + len(p.activeGoals) + len(p.openInvariants)
	if n == 0 {
		return nil
	}
	msgs := make([]Message, 0, n)
	for _, c := range p.constraints {
		msgs = append(msgs, Message{Role: "system", Content: c.Text})
	}
	for _, g := range p.activeGoals {
		msgs = append(msgs, Message{Role: "system", Content: g})
	}
	for _, inv := range p.openInvariants {
		msgs = append(msgs, Message{Role: "system", Content: inv})
	}
	return msgs
}

// SessionManager is a concurrency-safe implementation of Manager with
// deterministic tiered compaction and per-turn/per-session telemetry.
//
// When the pinned prefix alone exceeds CompactionPolicy.LowWatermarkTokens,
// SessionManager never alters or drops pinned content. Compaction evicts
// non-pinned entries to reduce the active window as far as possible without
// violating MinRecentTurns unless the active window still exceeds
// HighWatermarkTokens, and returns a best-effort CompactionRecord with nil error.
type SessionManager struct {
	mu           sync.Mutex
	sessionID    string
	policy       CompactionPolicy
	store        ArtifactStore
	ledger       telemetry.JSONLWriter
	seed         int64
	useWallClock bool

	baseline pinnedState
	pinned   pinnedState

	window        []windowEntry
	nextTurnIndex int

	artifactRefs     []ArtifactRef
	artifactRefIndex map[string]int

	records              []CompactionRecord
	pendingLedgerRecords []CompactionRecord
	turnHistory          []TurnMetrics

	prevSystemPrompt string
	prevMessages     []Message
	hasPrevPrompt    bool

	// onCompactTestHook is an unexported test-only hook invoked during compaction
	// before constraint verification to exercise constraint-violation fixtures.
	onCompactTestHook func(m *SessionManager)
}

var _ Manager = (*SessionManager)(nil)

// NewManager creates a new SessionManager after validating cfg.Policy and cfg options.
// Seed is used exactly as provided (including 0 and negative values); callers such as
// CLIs apply DefaultSeed (42) when a default is desired.
func NewManager(cfg ManagerConfig) (*SessionManager, error) {
	if err := cfg.Policy.Validate(); err != nil {
		return nil, err
	}
	if cfg.Store != nil && cfg.Summarizer != nil {
		return nil, fmt.Errorf("%w: cannot specify both Store and Summarizer; configure the summarizer on the custom Store", ErrInvalidInput)
	}
	store := cfg.Store
	if store == nil {
		store = NewArtifactStore(WithStoreSummarizer(cfg.Summarizer))
	}
	ledger := cfg.Ledger
	if ledger == nil {
		ledger = telemetry.NewLedger()
	}
	sessionID := cfg.SessionID
	if sessionID == "" {
		sessionID = "session-default"
	}
	initialPinned := pinnedState{
		activeGoals:    cloneStrings(cfg.ActiveGoals),
		openInvariants: cloneStrings(cfg.OpenInvariants),
	}
	return &SessionManager{
		sessionID:        sessionID,
		policy:           cfg.Policy,
		store:            store,
		ledger:           ledger,
		seed:             cfg.Seed,
		useWallClock:     cfg.UseWallClock,
		baseline:         clonePinnedState(initialPinned),
		pinned:           clonePinnedState(initialPinned),
		artifactRefIndex: make(map[string]int),
	}, nil
}

// SetPinnedPrefix sets the immutable system prompt and pinned constraints.
// Active goals and open invariants configured on the manager are preserved.
func (m *SessionManager) SetPinnedPrefix(sys string, c []Constraint) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cloned := make([]Constraint, len(c))
	copy(cloned, c)

	m.pinned.systemPrompt = sys
	m.pinned.constraints = cloned
	m.baseline = clonePinnedState(m.pinned)
	return nil
}

// SetPinnedGoalsAndInvariants sets the pinned active goals and open invariants
// and updates the immutable pinned baseline.
func (m *SessionManager) SetPinnedGoalsAndInvariants(goals, invariants []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.pinned.activeGoals = cloneStrings(goals)
	m.pinned.openInvariants = cloneStrings(invariants)
	m.baseline = clonePinnedState(m.pinned)
	return nil
}

// AppendTurn appends a turn to the active working window. Tool role messages
// are tagged as kind "tool_output"; all other roles are tagged as kind "turn".
func (m *SessionManager) AppendTurn(role, content string) error {
	kind := ArtifactKindTurn
	if role == "tool" {
		kind = ArtifactKindToolOutput
	}
	return m.AppendTurnWithKind(role, content, kind)
}

// AppendTurnWithKind appends a turn with an explicit artifact kind ("tool_output" or "turn").
func (m *SessionManager) AppendTurnWithKind(role, content, kind string) error {
	if role == "" {
		return fmt.Errorf("%w: empty role", ErrInvalidInput)
	}
	if !validArtifactKind(kind) {
		return fmt.Errorf("%w: unsupported turn kind %q", ErrInvalidInput, kind)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	entry := windowEntry{
		turnIndex: m.nextTurnIndex,
		role:      role,
		kind:      kind,
		content:   content,
		tokens:    telemetry.EstimateTokens(content),
	}
	m.nextTurnIndex++
	m.window = append(m.window, entry)
	return nil
}

// CompactIfNeeded runs deterministic tiered compaction if and only if projected
// prompt tokens are strictly greater than HighWatermarkTokens.
func (m *SessionManager) CompactIfNeeded() (*CompactionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.compactIfNeededLocked()
}

func (m *SessionManager) flushPendingLedgerLocked() error {
	written := 0
	for written < len(m.pendingLedgerRecords) {
		if err := RecordCompaction(m.ledger, m.pendingLedgerRecords[written]); err != nil {
			if written > 0 {
				remaining := make([]CompactionRecord, len(m.pendingLedgerRecords)-written)
				copy(remaining, m.pendingLedgerRecords[written:])
				m.pendingLedgerRecords = remaining
			}
			return err
		}
		written++
	}
	m.pendingLedgerRecords = nil
	return nil
}

func (m *SessionManager) compactIfNeededLocked() (*CompactionRecord, error) {
	retryErr := m.flushPendingLedgerLocked()

	pinnedTokens := m.pinned.tokens()
	tokensBefore := m.projectedTokensLocked()
	if tokensBefore <= m.policy.HighWatermarkTokens {
		return nil, retryErr
	}
	if len(m.window) == 0 {
		// Nothing in the active window can be evicted; never alter pinned prefix.
		return nil, retryErr
	}

	startWall := time.Now()
	target := m.policy.LowWatermarkTokens
	work := make([]windowEntry, len(m.window))
	copy(work, m.window)
	removed := make([]bool, len(work))
	currentTokens := tokensBefore

	evictedIDs := make([]string, 0)
	evictedSeen := make(map[string]struct{})
	newRefs := make([]ArtifactRef, 0)

	addEvicted := func(ref ArtifactRef) {
		if _, ok := evictedSeen[ref.RefID]; !ok {
			evictedSeen[ref.RefID] = struct{}{}
			evictedIDs = append(evictedIDs, ref.RefID)
		}
		newRefs = append(newRefs, ref)
	}

	protectedStart := len(work) - m.policy.MinRecentTurns
	if protectedStart < 0 {
		protectedStart = 0
	}

	replaceOrEvict := func(idx int) error {
		e := work[idx]
		ref, err := m.store.Put(e.kind, e.content)
		if err != nil {
			return err
		}
		compactContent := formatCompactRef(ref)
		compactTokens := telemetry.EstimateTokens(compactContent)
		if compactTokens < e.tokens {
			currentTokens = currentTokens - e.tokens + compactTokens
			work[idx] = windowEntry{
				turnIndex: e.turnIndex,
				role:      e.role,
				kind:      e.kind,
				content:   compactContent,
				tokens:    compactTokens,
				isRef:     true,
				ref:       ref,
			}
		} else {
			// Replacement would not reduce tokens; remove from active window
			// while keeping the original content stored losslessly in ArtifactStore.
			removed[idx] = true
			currentTokens -= e.tokens
		}
		addEvicted(ref)
		return nil
	}

	// Tier 1: replace or evict older tool outputs.
	for i := 0; i < protectedStart && currentTokens > target; i++ {
		if !removed[i] && !work[i].isRef && work[i].kind == ArtifactKindToolOutput {
			if err := replaceOrEvict(i); err != nil {
				return nil, errors.Join(retryErr, err)
			}
		}
	}

	// Tier 2: replace or evict older turns.
	for i := 0; i < protectedStart && currentTokens > target; i++ {
		if !removed[i] && !work[i].isRef && work[i].kind == ArtifactKindTurn {
			if err := replaceOrEvict(i); err != nil {
				return nil, errors.Join(retryErr, err)
			}
		}
	}

	// Tier 3: evict oldest compact references from the active window while
	// keeping them retrievable in the ArtifactStore.
	if currentTokens > target {
		for i := 0; i < protectedStart && currentTokens > target; i++ {
			if !removed[i] && work[i].isRef {
				removed[i] = true
				currentTokens -= work[i].tokens
				addEvicted(work[i].ref)
			}
		}
	}

	// Tier 4: if still over target (or over high watermark when pinned prefix
	// alone exceeds low watermark), compact/evict oldest remaining entries
	// while storing their original content losslessly.
	tier4Limit := target
	if pinnedTokens > target {
		// Pinned prefix alone exceeds LowWatermarkTokens; do not drop
		// protected recent turns unless we still exceed HighWatermarkTokens.
		tier4Limit = m.policy.HighWatermarkTokens
	}
	if currentTokens > tier4Limit {
		for i := 0; i < len(work) && currentTokens > tier4Limit; i++ {
			if !removed[i] && !work[i].isRef && work[i].kind == ArtifactKindToolOutput {
				if err := replaceOrEvict(i); err != nil {
					return nil, errors.Join(retryErr, err)
				}
			}
		}
	}
	if currentTokens > tier4Limit {
		for i := 0; i < len(work) && currentTokens > tier4Limit; i++ {
			if !removed[i] && !work[i].isRef {
				if err := replaceOrEvict(i); err != nil {
					return nil, errors.Join(retryErr, err)
				}
			}
		}
	}
	if currentTokens > tier4Limit {
		for i := 0; i < len(work) && currentTokens > tier4Limit; i++ {
			if removed[i] {
				continue
			}
			e := work[i]
			if !e.isRef {
				ref, err := m.store.Put(e.kind, e.content)
				if err != nil {
					return nil, errors.Join(retryErr, err)
				}
				addEvicted(ref)
			} else {
				addEvicted(e.ref)
			}
			removed[i] = true
			currentTokens -= e.tokens
		}
	}

	finalWork := make([]windowEntry, 0, len(work))
	for i, e := range work {
		if !removed[i] {
			finalWork = append(finalWork, e)
		}
	}

	// Snapshot pre-commit state so a constraint violation aborts the commit cleanly.
	prevWindow := m.window
	prevArtifactRefs := make([]ArtifactRef, len(m.artifactRefs))
	copy(prevArtifactRefs, m.artifactRefs)
	prevArtifactRefIndex := make(map[string]int, len(m.artifactRefIndex))
	for k, v := range m.artifactRefIndex {
		prevArtifactRefIndex[k] = v
	}

	// Tentatively apply compacted window and artifact reference registry.
	m.window = finalWork
	for _, ref := range newRefs {
		if _, exists := m.artifactRefIndex[ref.RefID]; !exists {
			m.artifactRefIndex[ref.RefID] = len(m.artifactRefs)
			m.artifactRefs = append(m.artifactRefs, ref)
		}
	}

	// Invoke test-only hook if present (used by retention-failure fixture tests).
	if m.onCompactTestHook != nil {
		m.onCompactTestHook(m)
	}

	verifyErr := m.verifyConstraintsLocked()
	constraintsRetained := verifyErr == nil
	if verifyErr != nil {
		// Abort commit: restore previous window, artifact registry, and pinned baseline.
		m.window = prevWindow
		m.artifactRefs = prevArtifactRefs
		m.artifactRefIndex = prevArtifactRefIndex
		m.pinned = clonePinnedState(m.baseline)
	}

	turnIdx := 0
	if m.nextTurnIndex > 0 {
		turnIdx = m.nextTurnIndex - 1
	}

	var latencyMs int64
	if m.useWallClock {
		latencyMs = time.Since(startWall).Milliseconds()
	} else {
		latencyMs = CompactionLatencyMs(m.seed, m.sessionID, turnIdx, tokensBefore)
	}

	var hitRatio float64
	if tokensBefore > 0 {
		hitRatio = round6(float64(pinnedTokens) / float64(tokensBefore))
	}

	tokensAfter := m.projectedTokensLocked()
	rec := CompactionRecord{
		SessionID:           m.sessionID,
		TurnIndex:           turnIdx,
		EvictedRefIDs:       evictedIDs,
		TokensBefore:        tokensBefore,
		TokensAfter:         tokensAfter,
		PrefixCacheHitRatio: hitRatio,
		ConstraintsRetained: constraintsRetained,
		CompactionLatencyMs: latencyMs,
	}

	m.records = append(m.records, cloneCompactionRecord(rec))
	m.pendingLedgerRecords = append(m.pendingLedgerRecords, cloneCompactionRecord(rec))

	var ledgerErr error
	if retryErr != nil {
		// Earlier pending records still failed to flush; preserve ordering by
		// keeping this record queued behind them for the next retry.
		ledgerErr = retryErr
	} else {
		ledgerErr = m.flushPendingLedgerLocked()
	}

	recCopy := cloneCompactionRecord(rec)
	if err := errors.Join(verifyErr, ledgerErr); err != nil {
		return &recCopy, err
	}
	return &recCopy, nil
}

// Assemble compacts the active window if needed, builds the domain-native
// AssembledPrompt, and records per-turn telemetry.
func (m *SessionManager) Assemble() (AssembledPrompt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, compactErr := m.compactIfNeededLocked()

	verifyErr := m.verifyConstraintsLocked()
	if verifyErr != nil {
		// Never return altered pinned content from Assemble.
		return AssembledPrompt{}, errors.Join(compactErr, verifyErr)
	}

	pinnedMsgs := m.pinned.messages()
	msgs := make([]Message, 0, len(pinnedMsgs)+len(m.window))
	msgs = append(msgs, pinnedMsgs...)
	for _, e := range m.window {
		msgs = append(msgs, Message{
			Role:    e.role,
			Content: e.content,
		})
	}

	estimated := telemetry.EstimateTokens(m.pinned.systemPrompt)
	for _, msg := range msgs {
		estimated += telemetry.EstimateTokens(msg.Content)
	}

	refs := make([]ArtifactRef, len(m.artifactRefs))
	copy(refs, m.artifactRefs)

	prefixHit := m.computeTurnPrefixCacheHitLocked(m.pinned.systemPrompt, msgs, estimated)

	turnIdx := 0
	if m.nextTurnIndex > 0 {
		turnIdx = m.nextTurnIndex - 1
	}
	constraintsRetained := rec == nil || rec.ConstraintsRetained
	tm := TurnMetrics{
		TurnIndex:           turnIdx,
		PromptTokens:        estimated,
		PrefixCacheHitRatio: prefixHit,
		ConstraintsRetained: constraintsRetained,
		Compacted:           rec != nil,
	}
	if rec != nil {
		tm.CompactionLatencyMs = rec.CompactionLatencyMs
	}
	m.turnHistory = append(m.turnHistory, tm)

	m.prevSystemPrompt = m.pinned.systemPrompt
	m.prevMessages = make([]Message, len(msgs))
	copy(m.prevMessages, msgs)
	m.hasPrevPrompt = true

	var recPtr *CompactionRecord
	if rec != nil {
		rc := cloneCompactionRecord(*rec)
		recPtr = &rc
	}

	prompt := AssembledPrompt{
		SystemPrompt:     m.pinned.systemPrompt,
		Messages:         msgs,
		ArtifactRefs:     refs,
		EstimatedTokens:  estimated,
		CompactionRecord: recPtr,
	}

	if compactErr != nil {
		return prompt, compactErr
	}
	return prompt, nil
}

// VerifyConstraints checks that the pinned system prompt, constraints, active
// goals, and open invariants remain byte-identical to the pinned baseline.
func (m *SessionManager) VerifyConstraints() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.verifyConstraintsLocked()
}

func (m *SessionManager) verifyConstraintsLocked() error {
	if m.pinned.systemPrompt != m.baseline.systemPrompt {
		return fmt.Errorf("%w: system prompt altered", ErrConstraintViolation)
	}
	if len(m.pinned.constraints) != len(m.baseline.constraints) {
		return fmt.Errorf("%w: constraint count mismatch (%d != %d)", ErrConstraintViolation, len(m.pinned.constraints), len(m.baseline.constraints))
	}
	for i, want := range m.baseline.constraints {
		got := m.pinned.constraints[i]
		if got.ID != want.ID || got.Text != want.Text {
			return fmt.Errorf("%w: constraint %q altered", ErrConstraintViolation, want.ID)
		}
	}
	if len(m.pinned.activeGoals) != len(m.baseline.activeGoals) {
		return fmt.Errorf("%w: active goals count mismatch", ErrConstraintViolation)
	}
	for i, want := range m.baseline.activeGoals {
		if m.pinned.activeGoals[i] != want {
			return fmt.Errorf("%w: active goal %d altered", ErrConstraintViolation, i)
		}
	}
	if len(m.pinned.openInvariants) != len(m.baseline.openInvariants) {
		return fmt.Errorf("%w: open invariants count mismatch", ErrConstraintViolation)
	}
	for i, want := range m.baseline.openInvariants {
		if m.pinned.openInvariants[i] != want {
			return fmt.Errorf("%w: open invariant %d altered", ErrConstraintViolation, i)
		}
	}
	return nil
}

// Retrieve losslessly recovers the original UTF-8 artifact payload by refID.
func (m *SessionManager) Retrieve(refID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store.Get(refID)
}

// Metrics returns aggregate per-session telemetry computed from recorded turns
// and compactions.
func (m *SessionManager) Metrics() SessionMetrics {
	m.mu.Lock()
	defer m.mu.Unlock()

	sm := SessionMetrics{
		SessionID:       m.sessionID,
		TurnCount:       len(m.turnHistory),
		CompactionCount: len(m.records),
	}

	var hitSum float64
	retainedCount := 0
	for _, tm := range m.turnHistory {
		if tm.PromptTokens > sm.PeakPromptTokens {
			sm.PeakPromptTokens = tm.PromptTokens
		}
		sm.CumulativePromptTokens += tm.PromptTokens
		hitSum += tm.PrefixCacheHitRatio
		if tm.ConstraintsRetained {
			retainedCount++
		}
	}
	if len(m.turnHistory) > 0 {
		sm.AvgPrefixCacheHitRatio = round6(hitSum / float64(len(m.turnHistory)))
		sm.ConstraintRetention = round6(float64(retainedCount) / float64(len(m.turnHistory)))
	} else {
		if m.verifyConstraintsLocked() == nil {
			sm.ConstraintRetention = 1.0
		}
	}

	if len(m.records) > 0 {
		latencies := make([]int64, len(m.records))
		for i, r := range m.records {
			latencies[i] = r.CompactionLatencyMs
			sm.TotalCompactionMs += r.CompactionLatencyMs
		}
		if p50, ok := telemetry.NearestRank(latencies, 50); ok {
			sm.CompactionLatencyP50Ms = &p50
		}
		if p95, ok := telemetry.NearestRank(latencies, 95); ok {
			sm.CompactionLatencyP95Ms = &p95
		}
	}
	return sm
}

// TurnHistory returns a copy of all recorded per-turn metrics.
func (m *SessionManager) TurnHistory() []TurnMetrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]TurnMetrics, len(m.turnHistory))
	copy(out, m.turnHistory)
	return out
}

// CompactionRecords returns a deep copy of all compaction audit records emitted
// by this manager.
func (m *SessionManager) CompactionRecords() []CompactionRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]CompactionRecord, len(m.records))
	for i, r := range m.records {
		out[i] = cloneCompactionRecord(r)
	}
	return out
}

// ExportLedgerJSON returns a read-only JSON array snapshot of compaction records
// written to the manager's ledger when the ledger supports JSON export (including
// the default telemetry.NewLedger()).
func (m *SessionManager) ExportLedgerJSON() ([]byte, error) {
	m.mu.Lock()
	l := m.ledger
	m.mu.Unlock()
	if exporter, ok := l.(interface{ ExportJSON() ([]byte, error) }); ok {
		return exporter.ExportJSON()
	}
	return nil, fmt.Errorf("%w: ledger does not support JSON export", ErrInvalidInput)
}

func (m *SessionManager) projectedTokensLocked() int64 {
	total := m.pinned.tokens()
	for _, e := range m.window {
		total += e.tokens
	}
	return total
}

func (m *SessionManager) computeTurnPrefixCacheHitLocked(sys string, msgs []Message, totalTokens int64) float64 {
	if totalTokens <= 0 {
		return 1.0
	}
	if !m.hasPrevPrompt {
		return round6(float64(m.pinned.tokens()) / float64(totalTokens))
	}
	if sys != m.prevSystemPrompt {
		return 0
	}
	shared := telemetry.EstimateTokens(sys)
	limit := len(msgs)
	if len(m.prevMessages) < limit {
		limit = len(m.prevMessages)
	}
	for i := 0; i < limit; i++ {
		if msgs[i].Role != m.prevMessages[i].Role || msgs[i].Content != m.prevMessages[i].Content {
			break
		}
		shared += telemetry.EstimateTokens(msgs[i].Content)
	}
	return round6(float64(shared) / float64(totalTokens))
}

func formatCompactRef(ref ArtifactRef) string {
	return fmt.Sprintf("[ref:%s] %s", ref.RefID, ref.Summary)
}

func cloneStrings(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

func cloneCompactionRecord(r CompactionRecord) CompactionRecord {
	out := r
	if r.EvictedRefIDs == nil {
		out.EvictedRefIDs = []string{}
	} else {
		out.EvictedRefIDs = make([]string, len(r.EvictedRefIDs))
		copy(out.EvictedRefIDs, r.EvictedRefIDs)
	}
	return out
}

// applyConstraintMutationForTest mutates active pinned constraints without
// updating baseline, used solely to exercise retention-failure fixture cases.
func (m *SessionManager) applyConstraintMutationForTest(constraintID, action, replacement string) {
	switch action {
	case "drop":
		filtered := make([]Constraint, 0, len(m.pinned.constraints))
		for _, c := range m.pinned.constraints {
			if c.ID == constraintID {
				continue
			}
			filtered = append(filtered, c)
		}
		m.pinned.constraints = filtered
	case "alter":
		for i := range m.pinned.constraints {
			if m.pinned.constraints[i].ID == constraintID {
				m.pinned.constraints[i].Text = replacement
			}
		}
	}
}
