package server

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/Autumn-27/artex/reflector"
	si "github.com/Autumn-27/artex/selfimprove"
)

// selfImproveRuntime is the live self-improve (ported from Tigga's
// enhanced/selfimprove) wiring: manager + background scanner + pending approval
// waiters.
type selfImproveRuntime struct {
	mgr     *si.Manager
	scanner *si.Scanner
	cancel  context.CancelFunc

	mu       sync.Mutex
	waiters  map[string]chan siApprovalDec
	approval si.ApprovalFunc
	thresh   *si.ThresholdStore
}

type siApprovalDec struct {
	approved bool
	comment  string
	timedOut bool
}

// initSelfImprove builds the self-improve runtime (always on when PostgreSQL is
// connected; level L1 / strength S2 by default — all write paths opt-in).
func (s *Server) initSelfImprove() {
	rt := &selfImproveRuntime{waiters: map[string]chan siApprovalDec{}}
	rt.approval = func(ctx context.Context, p *si.Proposal) (bool, string, bool, error) {
		ch := make(chan siApprovalDec, 1)
		rt.mu.Lock()
		rt.waiters[p.ID] = ch
		rt.mu.Unlock()
		defer func() {
			rt.mu.Lock()
			delete(rt.waiters, p.ID)
			rt.mu.Unlock()
		}()
		select {
		case d := <-ch:
			return d.approved, d.comment, d.timedOut, nil
		case <-ctx.Done():
			return false, "", true, nil
		}
	}

	dataDir := s.m.dir
	siData := filepath.Join(dataDir, "selfimprove")
	_ = os.MkdirAll(siData, 0o755)
	logger := zap.NewNop()

	ledger := si.NewLedger(2048)
	sink := si.NewFileSink(filepath.Join(siData, "ledger.jsonl"), logger)
	if sink != nil {
		ledger.SetSink(sink)
		_ = ledger.LoadTail(filepath.Join(siData, "ledger.jsonl"), 500)
	}
	gov := si.NewGovernor(si.L1, si.S2)
	detector := si.NewDetector(si.DefaultDetectorConfig())
	scout := si.NewScout()
	// Source 1: knowledge base (when kb enabled) — keyword search on the kb manager.
	kbSearch := func(ctx context.Context, q string, _ int) ([]si.KnowledgeHit, error) {
		_, mgr, ret, _, _ := s.kb.snapshot()
		if mgr == nil || ret == nil || strings.TrimSpace(q) == "" {
			return nil, nil
		}
		items, err := mgr.SearchItemsByKeyword(q, "")
		if err != nil {
			return nil, err
		}
		out := make([]si.KnowledgeHit, 0, len(items))
		for i, it := range items {
			if i >= 5 {
				break
			}
			out = append(out, si.KnowledgeHit{Title: it.Title, Snippet: it.Title, Path: it.FilePath, Score: 0.5})
		}
		return out, nil
	}
	scout.Register(si.KnowledgeSource{TopK: 5, Fn: kbSearch})
	// Source 2: local skills directory.
	scout.Register(si.LocalSkillSource{List: func() ([]si.SkillSummaryLite, error) {
		ents, err := os.ReadDir(s.skillDir)
		if err != nil {
			return nil, nil
		}
		var out []si.SkillSummaryLite
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			out = append(out, si.SkillSummaryLite{ID: e.Name(), Name: e.Name(), Description: ""})
		}
		return out, nil
	}})

	replays := si.NewReplayStore(filepath.Join(siData, "replays"), nil)
	acquirer := si.NewAcquirer(filepath.Join(siData, "staging"), si.StagingAdapters{
		StageSkill: func(ctx context.Context, dir string, c si.Candidate) error {
			name, body, err := siSkillFromCandidate(c)
			if err != nil {
				return err
			}
			_ = name
			skillDir := filepath.Join(dir, name)
			if err := os.MkdirAll(skillDir, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(body), 0o644)
		},
	})
	prover := si.NewProver(si.ProveAdapters{
		SandboxSmoke: func(ctx context.Context, script string) (int, string, error) {
			dir, err := os.MkdirTemp("", "si-smoke-*")
			if err != nil {
				return -1, "", err
			}
			defer os.RemoveAll(dir)
			f := filepath.Join(dir, "script.sh")
			if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
				return -1, "", err
			}
			cmd := exec.CommandContext(ctx, "sh", "-n", f)
			out, err := cmd.CombinedOutput()
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					return ee.ExitCode(), string(out), nil
				}
				return -1, string(out), err
			}
			return 0, string(out), nil
		},
	})
	prover.San = nil
	prover.SetSkillGovernor(gov)
	prover.SetNetworkAllowed(func() bool { return true })

	promoter := si.NewPromoter(si.PromoteAdapters{
		ActivateKnowledge: func(ctx context.Context, c si.Candidate) (string, error) {
			_, mgr, _, idx, _ := s.kb.snapshot()
			if mgr == nil || idx == nil {
				return "", errString("knowledge base is disabled")
			}
			cat := strings.TrimSpace(c.Category)
			if cat == "" {
				cat = "自我改进"
			}
			item, err := mgr.CreateItem(cat, c.Name, c.Content)
			if err != nil {
				return "", err
			}
			if err := idx.IndexItem(ctx, item.ID); err != nil {
				_ = mgr.DeleteItem(item.ID)
				return "", err
			}
			return item.ID, nil
		},
		RollbackKnowledge: func(ctx context.Context, itemID string) error {
			_, mgr, _, _, _ := s.kb.snapshot()
			if mgr == nil {
				return errString("knowledge base is disabled")
			}
			return mgr.DeleteItem(itemID)
		},
		ActivateSkill: func(ctx context.Context, c si.Candidate, stagedDir string) (string, error) {
			name, body, err := siSkillFromCandidate(c)
			if err != nil {
				return "", err
			}
			dst := filepath.Join(s.skillDir, name)
			if _, statErr := os.Stat(dst); statErr == nil {
				return "", errString("skill already exists: " + name)
			}
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(dst, "SKILL.md"), []byte(body), 0o644); err != nil {
				_ = os.RemoveAll(dst)
				return "", err
			}
			return name, nil
		},
		RollbackSkill: func(ctx context.Context, dirName string) error {
			if strings.TrimSpace(dirName) == "" {
				return errString("empty skill dirName")
			}
			return os.RemoveAll(filepath.Join(s.skillDir, dirName))
		},
	})

	strategyDir := filepath.Join(siData, "agents")
	backupRoot := filepath.Join(siData, "strategy_backup")
	_ = os.MkdirAll(strategyDir, 0o755)
	_ = os.MkdirAll(backupRoot, 0o755)
	s.seedStrategyDir(strategyDir)

	thresholdStore := si.NewThresholdStore(
		filepath.Join(siData, "strategy_thresholds.json"),
		func() string { return "standard" },
		reflector.ConfigForGear,
	)

	mgr := si.NewManager(si.Options{
		Logger:    logger,
		Governor:  gov,
		Detector:  detector,
		Scout:     scout,
		Ledger:    ledger,
		Replays:   replays,
		Acquirer:  acquirer,
		Prover:    prover,
		Promoter:  promoter,
		Proposals: si.NewProposalStore(filepath.Join(siData, "proposals.json")),
		Approval:  rt.approval,
		ProposalTTL: 30 * time.Minute,
		Strategy:  &si.StrategyDir{Dir: strategyDir, BackupRoot: backupRoot},
		ThresholdStore: thresholdStore,
		SkillsRoot: s.skillDir,
		AutoStrategy: strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_AUTO_STRATEGY")) == "1",
		AutoWriteback: strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_AUTO_WRITEBACK")) == "1",
		AutoSkill:    strings.TrimSpace(os.Getenv("CS2K_SELFIMPROVE_AUTO_SKILL")) == "1",
		ApplyReflector: func(c reflector.Config) {},
	})
	mgr.RecoverOnStartup()

	scanner := si.NewScanner(mgr, si.ScannerDeps{
		ActiveConversations: func(ctx context.Context, since time.Time) ([]string, error) {
			return s.siActiveExplorations(ctx, since)
		},
		Rows: func(ctx context.Context, conversationID string, since time.Time, limit int) ([]si.DetailRow, error) {
			return s.siActivityRows(ctx, conversationID, since, limit)
		},
		Gear: func() string { return "standard" },
	}, si.ScannerConfig{
		CursorFile: filepath.Join(siData, "cursor.json"),
		Replays:    replays,
	}, logger)

	ctx, cancel := context.WithCancel(s.ctx)
	rt.mgr = mgr
	rt.scanner = scanner
	rt.thresh = thresholdStore
	rt.cancel = cancel
	s.si = rt
	go scanner.Start(ctx)
	go s.syncStrategyLoop(ctx, strategyDir)
	log.Printf("[selfimprove] enabled: data_dir=%s", siData)
}

func errString(msg string) error { return &simpleErr{msg} }

type simpleErr struct{ s string }

func (e *simpleErr) Error() string { return e.s }

var siSkillNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
var siFmNameRE = regexp.MustCompile(`(?m)^name:\s*([A-Za-z0-9][A-Za-z0-9._-]*)\s*$`)

// siSkillFromCandidate extracts (dirName, SKILL.md body) from a skill candidate.
func siSkillFromCandidate(c si.Candidate) (string, string, error) {
	body := c.Content
	if strings.TrimSpace(body) == "" {
		body = c.Detail
	}
	name := ""
	if m := siFmNameRE.FindStringSubmatch(body); len(m) > 1 {
		name = m[1]
	}
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(c.Name))
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if !siSkillNameRE.MatchString(name) {
		return "", "", errString("invalid skill name: " + name)
	}
	return name, body, nil
}

// seedStrategyDir writes agents/<key>.md files from the DB prompts (or builtin
// defaults) when missing, so the strategy layer can edit them.
func (s *Server) seedStrategyDir(dir string) {
	if s.m.pg == nil {
		return
	}
	for _, key := range []string{"planner", "worker", "mainagent", "goals"} {
		p := filepath.Join(dir, key+".md")
		if _, err := os.Stat(p); err == nil {
			continue
		}
		text := ""
		if a, err := s.m.pg.GetAgentByKey(key); err == nil && a != nil {
			if t, terr := s.m.pg.CurrentPrompt(a.ID); terr == nil {
				text = t
			}
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		_ = os.WriteFile(p, []byte(text), 0o644)
	}
}

// syncStrategyLoop copies promoted strategy edits (agents/*.md in the strategy
// dir) into the agent_prompts table, so the running agents pick them up. Also
// handles rollback (files restored to the backup content).
func (s *Server) syncStrategyLoop(ctx context.Context, dir string) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.syncStrategyOnce(dir)
		}
	}
}

func (s *Server) syncStrategyOnce(dir string) {
	if s.m.pg == nil {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".md")
		b, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			continue
		}
		text := string(b)
		if strings.TrimSpace(text) == "" {
			continue
		}
		a, gerr := s.m.pg.GetAgentByKey(key)
		if gerr != nil || a == nil {
			continue
		}
		cur, cerr := s.m.pg.CurrentPrompt(a.ID)
		if cerr != nil || cur == text {
			continue
		}
		if _, serr := s.m.pg.SavePrompt(a.ID, text, "selfimprove strategy sync", "selfimprove"); serr != nil {
			log.Printf("[selfimprove] sync prompt %s: %v", key, serr)
		}
	}
}

// siActiveExplorations lists exploration ids that had activity since `since`.
func (s *Server) siActiveExplorations(ctx context.Context, since time.Time) ([]string, error) {
	if s.m.pg == nil {
		return nil, nil
	}
	rows, err := s.m.pg.QueryContext(ctx, `
SELECT DISTINCT exploration_id FROM activity
WHERE kind IN ('tool_use','tool_result') AND created_at >= $1
ORDER BY exploration_id`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out, rows.Err()
}

// siActivityRows reads tool_use/tool_result activity rows for one exploration
// in the DetailRow shape the selfimprove scanner expects.
func (s *Server) siActivityRows(ctx context.Context, conversationID string, since time.Time, limit int) ([]si.DetailRow, error) {
	if s.m.pg == nil {
		return nil, nil
	}
	expID, err := strconv.ParseInt(conversationID, 10, 64)
	if err != nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 4000
	}
	// Replay the whole window in chronological order; keep the newest `limit`
	// rows when the window is larger (subquery + outer ASC).
	rows, err := s.m.pg.QueryContext(ctx, `
SELECT id, kind, payload, created_at FROM (
  SELECT id,
         kind,
         json_build_object('toolName', COALESCE(tool,''), 'toolUseId', COALESCE(tool_use_id,''),
                           'arguments', COALESCE(detail,''), 'result', COALESCE(detail,''),
                           'isError', is_error, 'tool', COALESCE(tool,''))::text AS payload,
         created_at
  FROM activity
  WHERE exploration_id = $1 AND kind IN ('tool_use','tool_result') AND created_at >= $2
  ORDER BY created_at DESC, id DESC
  LIMIT $3
) t ORDER BY created_at ASC, id ASC`, expID, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []si.DetailRow
	for rows.Next() {
		var id int64
		var kind, payload string
		var at time.Time
		if err := rows.Scan(&id, &kind, &payload, &at); err != nil {
			return nil, err
		}
		out = append(out, si.DetailRow{
			ID: strconv.FormatInt(id, 10), EventType: kind, Data: payload,
			CreatedAt: at.Format("2006-01-02 15:04:05.999999999-07:00"), CreatedAtT: at,
		})
	}
	return out, rows.Err()
}

// --- HTTP handlers ---

func (s *Server) siGuard(w http.ResponseWriter) (*selfImproveRuntime, bool) {
	if s.si == nil || s.si.mgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "selfimprove is not enabled")
		return nil, false
	}
	return s.si, true
}

func (s *Server) siStatus(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	st := rt.mgr.Status()
	if rt.scanner != nil {
		hb := rt.scanner.Heartbeat()
		st["scan_count"] = hb.ScanCount
		if !hb.LastScanAt.IsZero() {
			st["last_scan_at"] = hb.LastScanAt
		}
		st["last_scan_summary"] = hb.LastSummary
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) siGetLevel(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"level": rt.mgr.Governor().Level().String()})
}

func (s *Server) siPutLevel(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		Level string `json:"level"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"level":"L0..L3"}`)
		return
	}
	lv, valid := si.ParseLevel(req.Level)
	if !valid {
		writeErr(w, http.StatusBadRequest, "invalid level, use L0/L1/L2/L3")
		return
	}
	rt.mgr.Governor().SetLevel(lv)
	writeJSON(w, http.StatusOK, map[string]any{"level": rt.mgr.Governor().Level().String()})
}

func (s *Server) siGetStrategy(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"strength": rt.mgr.Governor().Strength().String()})
}

func (s *Server) siPutStrategy(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		Strength string `json:"strength"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"strength":"S0..S3"}`)
		return
	}
	st, valid := si.ParseStrength(req.Strength)
	if !valid {
		writeErr(w, http.StatusBadRequest, "invalid strength, use S0/S1/S2/S3")
		return
	}
	rt.mgr.Governor().SetStrength(st)
	writeJSON(w, http.StatusOK, map[string]any{"strength": rt.mgr.Governor().Strength().String()})
}

func (s *Server) siLedger(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": rt.mgr.Ledger().Records(limit)})
}

func (s *Server) siAdvices(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	items := rt.mgr.Advices(limit)
	if items == nil {
		items = []si.Advice{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"advices": items})
}

func (s *Server) siObserve(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		Task   string `json:"task"`
		Signal string `json:"signal"`
		Reason string `json:"reason"`
	}
	if err := decode(w, r, &req); err != nil || req.Task == "" || req.Signal == "" {
		writeErr(w, http.StatusBadRequest, `body must be {"task","signal","reason"}`)
		return
	}
	rt.mgr.Ledger().Observe(si.CapabilityGap{TaskID: req.Task, Signal: req.Signal, Reason: req.Reason})
	go rt.mgr.OnSignal(req.Task, req.Signal, req.Reason)
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

func (s *Server) siScan(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	if rt.scanner == nil {
		writeErr(w, http.StatusServiceUnavailable, "scanner unavailable")
		return
	}
	go rt.scanner.ScanOnce(context.Background())
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

func (s *Server) siDetector(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"states": rt.mgr.Detector().States(), "blacklisted": rt.mgr.Detector().Blacklisted(),
	})
}

func (s *Server) siProposals(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	store := rt.mgr.Proposals()
	if store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"proposals": []si.Proposal{}})
		return
	}
	st := si.ProposalStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	list := store.List(st)
	if list == nil {
		list = []si.Proposal{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": list})
}

// siDecide approves or rejects a pending proposal (HITL decision).
func (s *Server) siDecide(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		ID      string `json:"id"`
		Approve bool   `json:"approve"`
		Comment string `json:"comment"`
	}
	if err := decode(w, r, &req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, `body must be {"id":"prop-...","approve":true|false,"comment":"..."}`)
		return
	}
	rt.mu.Lock()
	ch, waiting := rt.waiters[req.ID]
	rt.mu.Unlock()
	if !waiting {
		writeErr(w, http.StatusNotFound, "proposal is not awaiting approval: "+req.ID)
		return
	}
	select {
	case ch <- siApprovalDec{approved: req.Approve, comment: req.Comment}:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusConflict, "proposal already decided")
	}
}

func (s *Server) siRollback(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := decode(w, r, &req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, `body must be {"id":"prop-..."}`)
		return
	}
	if err := rt.mgr.RollbackProposal(r.Context(), req.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// siPutStrategyDiff submits a full-after strategy edit for a whitelisted key.
func (s *Server) siPutStrategyDiff(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		Key                string `json:"key"`
		After              string `json:"after"`
		ExpectedBeforeHash string `json:"expected_before_hash"`
		Note               string `json:"note"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"key":"agents/x.md","after":"..."}`)
		return
	}
	res, err := rt.mgr.ProposeStrategy(r.Context(), req.Key, req.After, req.ExpectedBeforeHash, req.Note)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) siStrategyPreview(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "id query parameter is required")
		return
	}
	before, after, err := rt.mgr.StrategyPreview(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "before": before, "after": after})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"before": before, "after": after})
}

func (s *Server) siProposeThreshold(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		Overrides map[string]int `json:"overrides"`
		Note      string         `json:"note"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"overrides":{...},"note":"..."}`)
		return
	}
	res, err := rt.mgr.ProposeThreshold(r.Context(), req.Overrides, req.Note)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) siGetThreshold(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	if rt.thresh == nil {
		writeJSON(w, http.StatusOK, map[string]any{"snapshot": nil, "effective": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshot": rt.thresh.Snapshot(), "effective": rt.thresh.EffectiveConfig()})
}

func (s *Server) siProposeSkill(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.siGuard(w)
	if !ok {
		return
	}
	var req struct {
		SkillMD string `json:"skill_md"`
		GapID   string `json:"gap_id"`
		Note    string `json:"note"`
	}
	if err := decode(w, r, &req); err != nil || (strings.TrimSpace(req.SkillMD) == "" && strings.TrimSpace(req.GapID) == "") {
		writeErr(w, http.StatusBadRequest, `body must be {"skill_md":"..."} or {"gap_id":"..."}`)
		return
	}
	id, err := rt.mgr.ProposeSkill(r.Context(), req.SkillMD, req.GapID, req.Note)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "proposal", "proposal_id": id})
}
