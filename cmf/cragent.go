/*
==================================================================================
Conflict Mitigation Framework (CMF) - Conflict Resolution (CR) Agent.

The paper assumes the CR Agent "can resolve any conflicts detected by the CD
Agent" and leaves its logic open. Its evaluation uses prioritisation: "If no
conflicts are detected, any decisions provided by xApps take effect in the
order they are provided. Otherwise, conflicts are reported into the CR Agent,
which decides if and when specific decisions take effect. In the considered
scenario, CMF can prioritize one of the conflicting xApps. If a given xApp is
prioritized, each of its decisions takes effect on the network regardless of
conflicts." The three modes compared there map to:

  - "CMF disabled"  -> ModeDisabled (no detection, every decision takes effect)
  - "prioritize MRO" -> ModePriority with Priority = ["MRO"]
  - "prioritize MLB" -> ModePriority with Priority = ["MLB"]

ModePriority generalises to an ordered list (highest priority first;
unlisted xApps share the lowest priority). A decision is blocked when it
conflicts with an effective decision of a strictly higher-priority xApp;
decisions of equal priority take effect in the order they are provided.
ModeNone detects and reports conflicts without blocking anything.

Implicit conflicts are detected post-action (ImCD) and cannot be prevented.
With ImplicitPenalty > 0 (ModePriority only) the CR Agent blocks, for that
period, further decisions of the lower-priority xApps involved on the
targets involved; with 0 it only records the conflict.
==================================================================================
*/

package cmf

import (
	"fmt"
	"sync"
	"time"
)

// CRMode selects the conflict resolution scheme.
type CRMode string

// CR modes.
const (
	ModeDisabled CRMode = "disabled"
	ModeNone     CRMode = "none"
	ModePriority CRMode = "priority"
)

// CRConfig configures the CR Agent.
type CRConfig struct {
	Mode            CRMode
	Priority        []string
	ImplicitPenalty time.Duration
}

// Verdict is the CR Agent's decision on one control message.
type Verdict struct {
	Allowed   bool             `json:"allowed"`
	Reason    string           `json:"reason,omitempty"`
	RecordID  string           `json:"recordId,omitempty"`
	Conflicts []ConflictSignal `json:"conflicts,omitempty"`
}

// CRAgent is the Conflict Resolution Agent.
type CRAgent struct {
	cfg  CRConfig
	rank map[string]int

	mu      sync.Mutex
	penalty map[string]time.Time // source|targetKey -> until
}

// NewCRAgent builds a CR Agent.
func NewCRAgent(cfg CRConfig) *CRAgent {
	c := &CRAgent{cfg: cfg, rank: map[string]int{}, penalty: map[string]time.Time{}}
	for i, s := range cfg.Priority {
		if _, dup := c.rank[s]; !dup {
			c.rank[s] = i
		}
	}
	return c
}

// Mode returns the configured mode.
func (c *CRAgent) Mode() CRMode { return c.cfg.Mode }

func (c *CRAgent) rankOf(source string) int {
	if r, ok := c.rank[source]; ok {
		return r
	}
	return len(c.cfg.Priority)
}

// Penalised reports whether msg is blocked by an active implicit-conflict penalty.
func (c *CRAgent) Penalised(msg ControlMessage, now time.Time) (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := msg.Source + "|" + msg.TargetKey()
	until, ok := c.penalty[key]
	if !ok {
		return false, ""
	}
	if now.After(until) {
		delete(c.penalty, key)
		return false, ""
	}
	return true, fmt.Sprintf("ImCD implicit conflict: %s blocked on %s until %s", msg.Source, msg.TargetKey(), FormatTimestamp(until))
}

// Resolve decides whether msg takes effect, given the conflicts DCD/ICD
// signalled for it.
func (c *CRAgent) Resolve(msg ControlMessage, signals []ConflictSignal) Verdict {
	v := Verdict{Allowed: true, Conflicts: signals}
	if len(signals) == 0 || c.cfg.Mode != ModePriority {
		return v
	}
	own := c.rankOf(msg.Source)
	for _, s := range signals {
		for _, d := range s.Decisions {
			other := d.Content
			if other.Source == msg.Source {
				continue
			}
			if c.rankOf(other.Source) < own {
				v.Allowed = false
				v.Reason = fmt.Sprintf("%s %s conflict with %s's '%s'=%s on %s (prioritized: %s)",
					s.Source, s.ConflictType, other.Source, other.TargetParameter, other.TargetValue,
					other.TargetKey(), other.Source)
				return v
			}
		}
	}
	return v
}

// OnImplicit handles an ImCD9 signal.
func (c *CRAgent) OnImplicit(sig ConflictSignal, now time.Time) {
	if c.cfg.Mode != ModePriority || c.cfg.ImplicitPenalty <= 0 {
		return
	}
	msgs := sig.Messages()
	best := len(c.cfg.Priority) + 1
	for _, m := range msgs {
		if r := c.rankOf(m.Source); r < best {
			best = r
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range msgs {
		if c.rankOf(m.Source) > best {
			c.penalty[m.Source+"|"+m.TargetKey()] = now.Add(c.cfg.ImplicitPenalty)
		}
	}
}
