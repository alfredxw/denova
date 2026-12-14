package builtin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

type SessionOpener interface {
	Session(context.Context, agentsession.Key) (*agent.Session, error)
	ListSessions(context.Context, agentsession.Selector) ([]agentsession.Key, error)
}

type LocalTaskOptions struct {
	Parallelism      int
	CompletionParent *agent.Session
	MaxResultBytes   int
	Self             TaskRef
}

type LocalTaskAgent struct {
	Name             string
	Description      string
	Opener           SessionOpener
	Identity         agentschema.CapabilityIdentity
	Attributes       map[string]string
	HostData         *agent.HostData
	LookupAttributes map[string]string
}

// LocalTasks executes named children through Agent -> Session -> Run without
// maintaining an authoritative in-process task map.
type LocalTasks struct {
	agents           map[string]LocalTaskAgent
	ordered          []TaskAgentInfo
	parallelism      int
	identity         agentschema.CapabilityIdentity
	completionParent *agent.Session
	maxResultBytes   int
	self             TaskRef
	watchMu          sync.Mutex
	watched          map[string]*agent.Run
}

var localTaskAdmissionMu sync.Mutex

func NewLocalTasks(options LocalTaskOptions, candidates ...LocalTaskAgent) (*LocalTasks, error) {
	if len(candidates) == 0 {
		return nil, errors.New("local tasks require at least one Agent")
	}
	if options.Parallelism <= 0 {
		return nil, errors.New("local tasks require positive parallelism")
	}
	if options.MaxResultBytes <= 0 {
		options.MaxResultBytes = defaultResultBytes
	}
	resolved := make(map[string]LocalTaskAgent, len(candidates))
	identities := make([]struct {
		Name, Description string
		Identity          agentschema.CapabilityIdentity
	}, 0, len(candidates))
	for i, c := range candidates {
		c.Name, c.Description = strings.TrimSpace(c.Name), strings.TrimSpace(c.Description)
		if c.Name == "" || c.Opener == nil || c.Identity.Kind == "" || c.Identity.Version == 0 {
			return nil, fmt.Errorf("local task Agent %d requires name, opener, and stable identity", i)
		}
		if _, dup := resolved[c.Name]; dup {
			return nil, fmt.Errorf("local task Agent %q is duplicated", c.Name)
		}
		c.Attributes = maps.Clone(c.Attributes)
		c.LookupAttributes = maps.Clone(c.LookupAttributes)
		c.HostData = agentschema.CloneHostData(c.HostData)
		if options.CompletionParent != nil {
			parentAttrs, err := agent.ChildSessionAttributes(options.CompletionParent.Key())
			if err != nil {
				return nil, err
			}
			if c.Attributes == nil {
				c.Attributes = make(map[string]string)
			}
			if c.LookupAttributes == nil {
				c.LookupAttributes = make(map[string]string)
			}
			for k, v := range parentAttrs {
				if existing := c.Attributes[k]; existing != "" && existing != v {
					return nil, fmt.Errorf("child Agent parent identity differs from completion parent")
				}
				c.Attributes[k], c.LookupAttributes[k] = v, v
			}
		}
		for k, v := range c.LookupAttributes {
			if c.Attributes[k] != v {
				return nil, fmt.Errorf("local task Agent %q lookup attribute %q is not immutable", c.Name, k)
			}
		}
		resolved[c.Name] = c
		identities = append(identities, struct {
			Name, Description string
			Identity          agentschema.CapabilityIdentity
		}{c.Name, c.Description, c.Identity})
	}
	sort.Slice(identities, func(i, j int) bool { return identities[i].Name < identities[j].Name })
	ordered := make([]TaskAgentInfo, len(identities))
	for i, c := range identities {
		ordered[i] = TaskAgentInfo{Name: c.Name, Description: c.Description}
	}
	return &LocalTasks{
		agents: resolved, ordered: ordered, parallelism: options.Parallelism, self: options.Self,
		completionParent: options.CompletionParent, maxResultBytes: options.MaxResultBytes,
		watched: make(map[string]*agent.Run),
		identity: toolsetIdentity("tasks.local", struct {
			Parallelism, MaxResultBytes int
			Agents                      any
		}{options.Parallelism, options.MaxResultBytes, identities}),
	}, nil
}

func (tasks *LocalTasks) Identity() agentschema.CapabilityIdentity {
	if tasks == nil {
		return agentschema.CapabilityIdentity{}
	}
	return tasks.identity
}

func (tasks *LocalTasks) ResultLimit() int { return tasks.maxResultBytes }

func (tasks *LocalTasks) Start(ctx context.Context, req TaskRequest) (Task, error) {
	cand, err := tasks.agent(req.Agent)
	if err != nil {
		return Task{}, err
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return Task{}, errors.New("task prompt is required")
	}
	cmdID := strings.TrimSpace(req.IdempotencyKey)
	if cmdID == "" {
		if cmdID, err = localTaskID("command"); err != nil {
			return Task{}, err
		}
	}
	sessionID := localTaskSessionID(cand.Name, cmdID)

	localTaskAdmissionMu.Lock()
	defer localTaskAdmissionMu.Unlock()
	if existing, found, err := tasks.existingTask(ctx, cand, sessionID, cmdID, prompt); err != nil {
		return Task{}, err
	} else if found {
		return existing, tasks.resumeCompletionTracking(ctx, existing)
	}
	if err := tasks.checkCapacity(ctx); err != nil {
		return Task{}, err
	}
	key := localTaskSessionKey(cand, sessionID)
	if tasks.completionParent != nil {
		if err := tasks.completionParent.RegisterChildTask(ctx, agent.ChildTask{Key: key}); err != nil {
			return Task{}, err
		}
	}
	sess, err := cand.Opener.Session(ctx, key)
	if err != nil {
		return Task{}, fmt.Errorf("open task Session: %w", err)
	}
	run, err := sess.Run(ctx, agent.Input{Text: prompt, IdempotencyKey: cmdID, HostData: agentschema.CloneHostData(cand.HostData)})
	if err != nil {
		if errors.Is(err, agentsession.ErrCommitUnknown) {
			return Task{}, fmt.Errorf("task Run admission is uncertain: %w", err)
		}
		if tasks.completionParent != nil {
			_, discardErr := tasks.completionParent.DiscardRejectedChildTask(context.Background(), sess)
			return Task{}, errors.Join(fmt.Errorf("start task Run: %w", err), discardErr)
		}
		snap, inspectErr := sess.Snapshot(context.Background())
		if inspectErr != nil || snap.ActiveRunID != "" || len(snap.QueuedRuns) != 0 || len(snap.RecentRuns) != 0 {
			return Task{}, errors.Join(fmt.Errorf("start task Run: %w", err), inspectErr)
		}
		if delErr := sess.Delete(context.Background()); delErr != nil {
			return Task{}, errors.Join(fmt.Errorf("start task Run: %w", err), fmt.Errorf("delete rejected task Session: %w", delErr))
		}
		return Task{}, fmt.Errorf("start task Run: %w", err)
	}
	ref := TaskRef{Agent: cand.Name, Session: sessionID, Run: run.ID()}
	receipt := run.Receipt()
	accepted := Task{Ref: ref, Status: "running", Receipt: &receipt}
	if err := tasks.trackTaskCompletion(ctx, ref); err != nil {
		return accepted, err
	}
	tasks.watchCompletion(ctx, run, ref)
	return accepted, nil
}

func (tasks *LocalTasks) FollowUp(ctx context.Context, ref TaskRef, input agent.Input) (Task, error) {
	cand, err := tasks.agent(ref.Agent)
	if err != nil {
		return Task{}, err
	}
	localTaskAdmissionMu.Lock()
	defer localTaskAdmissionMu.Unlock()
	sess, err := tasks.openExisting(ctx, cand, ref.Session)
	if err != nil {
		return Task{}, err
	}
	snap, err := sess.Snapshot(ctx)
	if err != nil {
		return Task{}, err
	}
	_, acceptedBefore, err := sess.CommandSnapshot(ctx, input.IdempotencyKey)
	if err != nil {
		return Task{}, err
	}
	if snap.ActiveRunID == "" && !acceptedBefore {
		if err := tasks.checkCapacity(ctx); err != nil {
			return Task{}, err
		}
	}
	input.HostData = agentschema.CloneHostData(cand.HostData)
	receipt, err := sess.FollowUp(ctx, input)
	if err != nil {
		return Task{}, err
	}
	ref.Run = receipt.RunID
	return tasks.attachAndWatchRun(ctx, sess, ref, receipt)
}

func (tasks *LocalTasks) SendMessage(ctx context.Context, ref TaskRef, input agent.Input) (agentevent.CommandReceipt, error) {
	cand, err := tasks.agent(ref.Agent)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	localTaskAdmissionMu.Lock()
	defer localTaskAdmissionMu.Unlock()
	sess, err := tasks.openExisting(ctx, cand, ref.Session)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	input.HostData = nil
	if active, found, err := sess.Active(ctx); err != nil {
		return agentevent.CommandReceipt{}, err
	} else if found {
		orig, _, err := sess.RunInput(ctx, active.ID())
		if err != nil {
			return agentevent.CommandReceipt{}, err
		}
		input.HostData = orig.HostData
	}
	if tasks.completionParent != nil {
		if err := tasks.completionParent.RegisterChildTask(ctx, agent.ChildTask{Key: sess.Key()}); err != nil {
			return agentevent.CommandReceipt{}, err
		}
	}
	queued, err := sess.Queue(ctx, input)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	return queued.Receipt(), nil
}

func (tasks *LocalTasks) Resume(ctx context.Context, ref TaskRef, req agent.ResumeRequest) (Task, error) {
	localTaskAdmissionMu.Lock()
	defer localTaskAdmissionMu.Unlock()
	_, sess, err := tasks.open(ctx, ref)
	if err != nil {
		return Task{}, err
	}
	snap, err := sess.Snapshot(ctx)
	if err != nil {
		return Task{}, err
	}
	if _, accepted := sess.AcceptedControl(req.IdempotencyKey); !accepted {
		if snap.ActiveRunID != ref.Run {
			return Task{}, agentschema.ErrNoActiveRun
		}
		if snap.ActiveStatus != agentschema.ResultSuspended {
			return Task{}, ErrTaskInvalidState
		}
		if err := tasks.checkCapacity(ctx); err != nil {
			return Task{}, err
		}
	}
	if req.RunID != "" && req.RunID != ref.Run {
		return Task{}, errors.New("resume Run ID does not match the task ref")
	}
	req.RunID = ref.Run
	run, receipt, err := sess.ResumeRunWithReceipt(ctx, req)
	if err != nil {
		return Task{}, err
	}
	if run == nil {
		return Task{Ref: ref, Receipt: &receipt}, nil
	}
	return tasks.trackAndSnapshotRun(ctx, sess, run, ref, receipt)
}

func (tasks *LocalTasks) attachAndWatchRun(ctx context.Context, sess *agent.Session, ref TaskRef, receipt agentevent.CommandReceipt) (Task, error) {
	accepted := Task{Ref: ref, Receipt: &receipt}
	run, found, err := sess.AttachRun(ctx, ref.Run)
	if err != nil {
		return accepted, err
	}
	if !found {
		return accepted, errors.New("accepted child Run was not found")
	}
	return tasks.trackAndSnapshotRun(ctx, sess, run, ref, receipt)
}

func (tasks *LocalTasks) trackAndSnapshotRun(ctx context.Context, sess *agent.Session, run *agent.Run, ref TaskRef, receipt agentevent.CommandReceipt) (Task, error) {
	accepted := Task{Ref: ref, Receipt: &receipt}
	if err := tasks.trackTaskCompletion(ctx, ref); err != nil {
		return accepted, err
	}
	tasks.watchCompletion(ctx, run, ref)
	snap, err := sess.Snapshot(ctx)
	if err != nil {
		return accepted, err
	}
	task, err := taskFromSnapshot(ref, snap)
	if err != nil {
		return accepted, err
	}
	task.Receipt = &receipt
	return task, nil
}

func (tasks *LocalTasks) Interrupt(ctx context.Context, ref TaskRef, req agent.SuspendRequest) (agentevent.CommandReceipt, error) {
	_, sess, err := tasks.open(ctx, ref)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	req.RunID = ref.Run
	susp, err := sess.SuspendAndClose(ctx, req)
	return susp.Receipt, err
}

func (tasks *LocalTasks) Steer(ctx context.Context, ref TaskRef, input agent.Input) (agentevent.CommandReceipt, error) {
	sess, run, err := tasks.attachRun(ctx, ref)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	orig, _, err := sess.RunInput(ctx, ref.Run)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	input.HostData = orig.HostData
	return run.Steer(ctx, input)
}

func (tasks *LocalTasks) Respond(ctx context.Context, ref TaskRef, interactionID string, resp agentinteraction.InteractionResponse) error {
	_, run, err := tasks.attachRun(ctx, ref)
	if err != nil {
		return err
	}
	return run.Respond(ctx, strings.TrimSpace(interactionID), resp)
}

func (tasks *LocalTasks) Abort(ctx context.Context, ref TaskRef, req agentevent.AbortRequest) (agentevent.CommandReceipt, error) {
	_, run, err := tasks.attachRun(ctx, ref)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	return run.Abort(ctx, req)
}

func (tasks *LocalTasks) attachRun(ctx context.Context, ref TaskRef) (*agent.Session, *agent.Run, error) {
	_, sess, err := tasks.open(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	run, found, err := sess.AttachRun(ctx, ref.Run)
	if err == nil && !found {
		err = ErrTaskNotFound
	}
	return sess, run, err
}

func (tasks *LocalTasks) Observe(ctx context.Context, ref TaskRef, cursor string) (TaskObservation, error) {
	return retryClosedTaskRead(ctx, func() (TaskObservation, error) {
		_, sess, err := tasks.open(ctx, ref)
		if err != nil {
			return TaskObservation{}, err
		}
		after, err := parseTaskCursor(cursor)
		if err != nil {
			return TaskObservation{}, err
		}
		obs, err := sess.Observe(ctx, after)
		if err != nil {
			return TaskObservation{}, err
		}
		task, err := tasks.taskFromSessionSnapshot(ctx, sess, ref, obs.Snapshot)
		if err != nil {
			return TaskObservation{}, err
		}
		res := TaskObservation{Task: task}
		res.Events, res.Cursor, res.Output, res.Incomplete, err = collectTaskEvents(ctx, obs, ref.Run, after)
		if res.Output == "" {
			res.Output = taskSnapshotOutput(obs.Snapshot, ref.Run)
		}
		terminal := isTaskTerminal(res.Task.Status)
		if err == nil && res.Output == "" && terminal {
			var replayIncomplete bool
			res.Output, replayIncomplete, err = replayTaskFinal(ctx, sess, ref.Run, obs.Snapshot.RetentionStart)
			res.Incomplete = res.Incomplete || replayIncomplete
		}
		if res.Output != "" {
			res.Task.Output = res.Output
		}
		if terminal && obs.Snapshot.ActiveRunID == "" && len(obs.Snapshot.QueuedRuns) == 0 {
			err = errors.Join(err, sess.Close(context.Background()))
		}
		return res, err
	})
}

type agentListCursor struct{ Scope, Kind, After string }

func (tasks *LocalTasks) ListAgents(ctx context.Context, input ListAgentsInput) (ListAgentsOutput, error) {
	if input.Kind == "" {
		input.Kind = "instances"
	}
	if input.Limit == 0 {
		input.Limit = 20
	}
	if input.Kind != "instances" && input.Kind != "definitions" || input.Limit < 1 || input.Limit > 100 {
		return ListAgentsOutput{}, fmt.Errorf("%w: invalid list kind or limit", ErrTaskInvalidInput)
	}
	if input.Kind == "instances" && validateTaskSessionRef(tasks.self) != nil {
		return ListAgentsOutput{}, fmt.Errorf("%w: instance discovery requires the caller identity", agentschema.ErrCapabilityUnsupported)
	}
	selectors := make([]agentsession.Selector, 0, len(tasks.ordered))
	for _, c := range tasks.ordered {
		selectors = append(selectors, taskSessionSelector(tasks.agents[c.Name], ""))
	}
	scope := toolsetIdentity("agent.list", struct {
		Self      TaskRef
		Selectors []agentsession.Selector
	}{tasks.self, selectors}).ConfigHash
	pos := agentListCursor{Scope: scope, Kind: input.Kind}
	if input.Cursor != "" {
		enc, err := base64.RawURLEncoding.DecodeString(input.Cursor)
		if err != nil || json.Unmarshal(enc, &pos) != nil || pos.Scope != scope || pos.Kind != input.Kind {
			return ListAgentsOutput{}, fmt.Errorf("%w: list cursor belongs to another scope or kind", ErrTaskInvalidInput)
		}
	}
	out := ListAgentsOutput{Kind: input.Kind, Self: tasks.self, Agents: []AgentSummary{}, Definitions: []AgentDefinition{}}
	var names []string
	keys := make(map[string]agentsession.Key)
	cands := make(map[string]LocalTaskAgent)
	for _, info := range tasks.ordered {
		if input.Kind == "definitions" {
			names = append(names, info.Name)
			continue
		}
		cand := tasks.agents[info.Name]
		sessions, err := taskSessionKeys(ctx, cand, "")
		if err != nil {
			return ListAgentsOutput{}, err
		}
		for _, k := range sessions {
			name := info.Name + "\x00" + k.ID
			if _, dup := keys[name]; dup {
				return ListAgentsOutput{}, fmt.Errorf("ambiguous child Session %q", k.ID)
			}
			names, keys[name], cands[name] = append(names, name), k, cand
		}
	}
	sort.Strings(names)
	start := sort.Search(len(names), func(i int) bool { return names[i] > pos.After })
	end := min(start+input.Limit, len(names))
	for offset, name := range names[start:end] {
		if input.Kind == "definitions" {
			desc, trunc := boundAgentText(tasks.agents[name].Description, 2048)
			out.Definitions = append(out.Definitions, AgentDefinition{Agent: name, Description: desc, DescriptionTruncated: trunc})
			if enc, _ := json.Marshal(out); len(enc) > tasks.maxResultBytes-2048 {
				out.Definitions = out.Definitions[:len(out.Definitions)-1]
				end = start + offset
				break
			}
			continue
		}
		cand := cands[name]
		reader, ok := cand.Opener.(interface {
			InspectSession(context.Context, agentsession.Key) (agentevent.SessionSnapshot, error)
		})
		if !ok {
			return ListAgentsOutput{}, agentschema.ErrCapabilityUnsupported
		}
		snap, err := reader.InspectSession(ctx, keys[name])
		if err != nil {
			return ListAgentsOutput{}, err
		}
		ref := TaskRef{Agent: cand.Name, Session: keys[name].ID}
		summary := AgentSummary{Ref: ref}
		for _, q := range snap.QueuedRuns {
			if q.Delivery == agentevent.DeliveryNextTurn {
				summary.QueuedCount++
			}
		}
		if snap.ActiveRunID != "" {
			runRef := ref
			runRef.Run = snap.ActiveRunID
			task, err := taskFromSnapshot(runRef, snap)
			if err != nil {
				return ListAgentsOutput{}, err
			}
			summary.ActiveRun = &agentRunSnapshot{Ref: runRef, Status: task.Status, Reason: task.Reason}
		}
		if len(snap.RecentRuns) > 0 {
			last := snap.RecentRuns[len(snap.RecentRuns)-1]
			runRef := ref
			runRef.Run = last.ID
			summary.LastSettledRun = &agentRunSnapshot{Ref: runRef, Status: string(last.Status), Reason: last.Reason}
		}
		out.Agents = append(out.Agents, summary)
		if enc, _ := json.Marshal(out); len(enc) > tasks.maxResultBytes-2048 {
			out.Agents = out.Agents[:len(out.Agents)-1]
			end = start + offset
			break
		}
	}
	if end == start && end < len(names) {
		return ListAgentsOutput{}, ErrAgentResultTooLarge
	}
	if end < len(names) {
		pos.After = names[end-1]
		enc, _ := json.Marshal(pos)
		out.NextCursor = base64.RawURLEncoding.EncodeToString(enc)
	}
	return out, nil
}

func (tasks *LocalTasks) existingTask(ctx context.Context, cand LocalTaskAgent, sessionID, cmdID, prompt string) (Task, bool, error) {
	keys, err := taskSessionKeys(ctx, cand, sessionID)
	if err != nil || len(keys) == 0 {
		return Task{}, false, err
	}
	if len(keys) > 1 {
		return Task{}, false, errors.New("task Session identity is ambiguous")
	}
	sess, err := cand.Opener.Session(ctx, keys[0])
	if err != nil {
		return Task{}, false, err
	}
	exact, found, err := sess.CommandSnapshot(ctx, cmdID)
	if err != nil {
		return Task{}, false, err
	}
	if !found {
		snap, err := sess.Snapshot(ctx)
		if err != nil {
			return Task{}, false, err
		}
		if snap.ActiveRunID == "" && len(snap.QueuedRuns) == 0 && len(snap.RecentRuns) == 0 {
			return Task{}, false, nil
		}
		return Task{}, false, errors.New("task Session idempotency identity is inconsistent")
	}
	ref := TaskRef{Agent: cand.Name, Session: sessionID, Run: exact.Receipt.RunID}
	orig, found, err := sess.RunInput(ctx, ref.Run)
	if err != nil {
		return Task{}, false, err
	}
	if !found || orig.Text != prompt {
		return Task{}, false, agent.ErrIdempotencyConflict
	}
	snap, err := sess.Snapshot(ctx)
	if err != nil {
		return Task{}, false, err
	}
	task, taskErr := tasks.taskFromSessionSnapshot(ctx, sess, ref, snap)
	if exact.Result != nil && snap.ActiveRunID == "" && len(snap.QueuedRuns) == 0 {
		taskErr = errors.Join(taskErr, sess.Close(context.Background()))
	}
	return task, true, taskErr
}

func (tasks *LocalTasks) checkCapacity(ctx context.Context) error {
	total := 0
	for _, cand := range tasks.agents {
		sel := taskSessionSelector(cand, "")
		if counter, ok := cand.Opener.(interface {
			CountActiveSessions(context.Context, agentsession.Selector) (int, error)
		}); ok {
			n, err := counter.CountActiveSessions(ctx, sel)
			if err != nil {
				return fmt.Errorf("count active tasks: %w", err)
			}
			total += n
			continue
		}
		keys, err := cand.Opener.ListSessions(ctx, sel)
		if err != nil {
			return fmt.Errorf("count active tasks: %w", err)
		}
		for _, k := range keys {
			sess, err := cand.Opener.Session(ctx, k)
			if err != nil {
				return fmt.Errorf("count active tasks: %w", err)
			}
			snap, err := sess.Snapshot(ctx)
			if err != nil {
				return fmt.Errorf("count active tasks: %w", err)
			}
			if snap.ActiveRunID != "" && snap.ActiveStatus != agentschema.ResultSuspended {
				total++
			} else if snap.ActiveRunID == "" {
				if err := sess.Close(context.Background()); err != nil {
					return fmt.Errorf("count active tasks: %w", err)
				}
			}
		}
	}
	if total >= tasks.parallelism {
		return fmt.Errorf("%w: %d active tasks reached the configured limit of %d", ErrTaskCapacityExceeded, total, tasks.parallelism)
	}
	return nil
}

func (tasks *LocalTasks) open(ctx context.Context, ref TaskRef) (LocalTaskAgent, *agent.Session, error) {
	cand, err := tasks.agent(ref.Agent)
	if err != nil {
		return LocalTaskAgent{}, nil, err
	}
	if strings.TrimSpace(ref.Session) == "" || strings.TrimSpace(ref.Run) == "" {
		return LocalTaskAgent{}, nil, errors.New("task ref requires agent, session, and run")
	}
	sess, err := tasks.openExisting(ctx, cand, ref.Session)
	return cand, sess, err
}

func (tasks *LocalTasks) openExisting(ctx context.Context, cand LocalTaskAgent, sessionID string) (*agent.Session, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("task Session ID is required")
	}
	keys, err := taskSessionKeys(ctx, cand, sessionID)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, ErrTaskNotFound
	}
	if len(keys) != 1 {
		return nil, errors.New("task Session identity is ambiguous")
	}
	return cand.Opener.Session(ctx, keys[0])
}

func taskSessionKeys(ctx context.Context, cand LocalTaskAgent, sessionID string) ([]agentsession.Key, error) {
	if exact, ok := cand.Opener.(interface {
		SessionExists(context.Context, agentsession.Key) (bool, error)
	}); ok && sessionID != "" && maps.Equal(cand.Attributes, cand.LookupAttributes) {
		key := localTaskSessionKey(cand, sessionID)
		found, err := exact.SessionExists(ctx, key)
		if err != nil || !found {
			return nil, err
		}
		return []agentsession.Key{key}, nil
	}
	return cand.Opener.ListSessions(ctx, taskSessionSelector(cand, sessionID))
}

func taskSessionSelector(cand LocalTaskAgent, sessionID string) agentsession.Selector {
	attrs := maps.Clone(cand.LookupAttributes)
	if attrs == nil {
		attrs = make(map[string]string, 1)
	}
	attrs["agent"] = cand.Name
	return agentsession.Selector{Namespace: "task." + cand.Name, ID: sessionID, Attributes: attrs}
}

func localTaskSessionKey(cand LocalTaskAgent, sessionID string) agentsession.Key {
	attrs := maps.Clone(cand.Attributes)
	if attrs == nil {
		attrs = make(map[string]string, 1)
	}
	attrs["agent"] = cand.Name
	return agentsession.Key{Namespace: "task." + cand.Name, ID: sessionID, Attributes: attrs}
}

func (tasks *LocalTasks) agent(name string) (LocalTaskAgent, error) {
	if tasks == nil {
		return LocalTaskAgent{}, errors.New("local tasks are unavailable")
	}
	if name = strings.TrimSpace(name); name == "" {
		name = DefaultTaskAgentName
	}
	cand, ok := tasks.agents[name]
	if !ok {
		return LocalTaskAgent{}, fmt.Errorf("%w: Agent %q", ErrTaskNotFound, name)
	}
	return cand, nil
}

func localTaskSessionID(agentName, commandID string) string {
	return toolsetIdentity("task.session", struct{ Agent, Command string }{agentName, commandID}).ConfigHash[:32]
}

func localTaskID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate task id: %w", err)
	}
	return prefix + "-" + hex.EncodeToString(b[:]), nil
}

func retryClosedTaskRead[T any](ctx context.Context, read func() (T, error)) (T, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
		v, err := read()
		if !errors.Is(err, agentschema.ErrSessionClosed) {
			return v, err
		}
		runtime.Gosched()
	}
}

func (tasks *LocalTasks) taskFromSessionSnapshot(ctx context.Context, sess *agent.Session, ref TaskRef, snap agentevent.SessionSnapshot) (Task, error) {
	task, err := taskFromSnapshot(ref, snap)
	if errors.Is(err, ErrTaskNotFound) {
		exact, found, lookupErr := sess.RunSnapshot(ctx, ref.Run)
		if lookupErr != nil {
			return Task{}, lookupErr
		}
		if found && exact.Result != nil {
			return Task{Ref: ref, Status: string(exact.Result.Status), Reason: exact.Result.Reason, Output: exact.Output, Receipt: &exact.Receipt}, nil
		}
	}
	if err != nil || task.Output != "" || !isTaskTerminal(task.Status) {
		return task, err
	}
	out, _, replayErr := replayTaskFinal(ctx, sess, ref.Run, snap.RetentionStart)
	task.Output = out
	return task, replayErr
}

func taskFromSnapshot(ref TaskRef, snap agentevent.SessionSnapshot) (Task, error) {
	status := taskStatus(snap, ref.Run)
	if status == "unknown" {
		return Task{}, ErrTaskNotFound
	}
	receipt := agentevent.CommandReceipt{RunID: ref.Run}
	if snap.ActiveRunID == ref.Run {
		receipt.CommandID, receipt.Cursor = snap.ActiveCommandID, snap.ActiveReceiptCursor
	}
	for _, q := range snap.QueuedRuns {
		if q.ID == ref.Run {
			receipt.CommandID, receipt.Cursor = q.CommandID, q.ReceiptCursor
		}
	}
	reason := ""
	for _, r := range snap.RecentRuns {
		if r.ID == ref.Run {
			receipt.CommandID, receipt.Cursor, reason = r.CommandID, r.ReceiptCursor, r.Reason
		}
	}
	return Task{Ref: ref, Status: status, Reason: reason, Output: taskSnapshotOutput(snap, ref.Run), Receipt: &receipt}, nil
}

func isTaskTerminal(status string) bool {
	switch status {
	case string(agentschema.ResultCompleted), string(agentschema.ResultFailed), string(agentschema.ResultIncomplete),
		string(agentschema.ResultBlocked), string(agentschema.ResultAborted):
		return true
	default:
		return false
	}
}

func taskStatus(snap agentevent.SessionSnapshot, runID string) string {
	if snap.ActiveRunID == runID {
		switch {
		case snap.ActiveStatus == agentschema.ResultSuspended:
			return string(agentschema.ResultSuspended)
		case snap.ActiveAbortPending:
			return "aborting"
		case len(snap.PendingInteractions) != 0:
			return "waiting_input"
		default:
			return "running"
		}
	}
	for _, q := range snap.QueuedRuns {
		if q.ID == runID && q.Delivery == agentevent.DeliveryNextTurn {
			return "queued"
		}
	}
	for _, r := range snap.RecentRuns {
		if r.ID == runID {
			return string(r.Status)
		}
	}
	return "unknown"
}

func taskSnapshotOutput(snap agentevent.SessionSnapshot, runID string) string {
	if snap.ActiveRunID == runID {
		return snap.ActiveOutput.Content
	}
	for _, r := range snap.RecentRuns {
		if r.ID == runID {
			return r.Output
		}
	}
	return ""
}

func parseTaskCursor(value string) (agentevent.Cursor, error) {
	if value = strings.TrimSpace(value); value == "" {
		return 0, nil
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid task cursor: %w", err)
	}
	return agentevent.Cursor(parsed), nil
}

func collectTaskEvents(ctx context.Context, obs agentevent.Observation, runID string, after agentevent.Cursor) ([]TaskEvent, string, string, bool, error) {
	var events []TaskEvent
	var output string
	target, cursor := obs.Snapshot.Cursor, after
	if obs.Snapshot.RetentionStart > target || cursor >= target {
		return nil, strconv.FormatUint(uint64(target), 10), "", obs.Snapshot.MessagesTruncated, nil
	}
	for {
		select {
		case ev, ok := <-obs.Events:
			if !ok {
				return events, strconv.FormatUint(uint64(cursor), 10), output, true, nil
			}
			cursor = ev.Cursor
			if ev.RunID == runID {
				proj := TaskEvent{Cursor: strconv.FormatUint(uint64(ev.Cursor), 10), Type: agentevent.PayloadType(ev.Payload), Run: ev.RunID, Event: ev}
				switch p := ev.Payload.(type) {
				case agentevent.AssistantDelta:
					proj.Text = p.Delta
				case agentevent.ThinkingDelta:
					proj.Text = p.Delta
				case agentevent.AssistantFinal:
					proj.Text, output = p.Content, p.Content
				case agentevent.ToolStarted:
					proj.Tool = p.Name
				case agentevent.ToolProgress:
					proj.Tool, proj.Text = p.Name, p.Delta
				case agentevent.ToolFinished:
					proj.Tool, proj.Text = p.Name, p.Result
				case agentevent.RunSettled:
					proj.Text = string(p.Status)
				}
				events = append(events, proj)
			}
			if cursor >= target {
				return events, strconv.FormatUint(uint64(target), 10), output, obs.Snapshot.MessagesTruncated, nil
			}
		case err, ok := <-obs.Errors:
			if ok && err != nil {
				return events, strconv.FormatUint(uint64(cursor), 10), output, true, err
			}
			obs.Errors = nil
		case <-ctx.Done():
			return events, strconv.FormatUint(uint64(cursor), 10), output, true, ctx.Err()
		}
	}
}

func replayTaskFinal(ctx context.Context, sess *agent.Session, runID string, retentionStart agentevent.Cursor) (string, bool, error) {
	after := agentevent.Cursor(0)
	if retentionStart > 0 {
		after = retentionStart - 1
	}
	obs, err := sess.Observe(ctx, after)
	if err != nil {
		return "", true, err
	}
	_, _, output, incomplete, err := collectTaskEvents(ctx, obs, runID, after)
	return output, incomplete || output == "", err
}

var _ TaskExecutor = (*LocalTasks)(nil)
