// CR Agent (Conflict Resolution) do CMF.
//
// O artigo supõe que o CR Agent "consegue resolver qualquer conflito detectado
// pelo CD Agent" e deixa a sua lógica em aberto. A avaliação usa priorização:
// sem conflito, as decisões dos xApps entram em vigor na ordem em que chegam;
// com conflito, o CR Agent decide se e quando cada decisão entra em vigor, e
// cada decisão do xApp priorizado entra em vigor apesar dos conflitos. Os três
// modos comparados no artigo correspondem a:
//
//   - "CMF disabled"   -> ModeDisabled (sem detecção, toda decisão vale)
//   - "prioritize MRO" -> ModePriority com Priority = ["MRO"]
//   - "prioritize MLB" -> ModePriority com Priority = ["MLB"]
//
// ModePriority generaliza para uma lista ordenada (maior prioridade primeiro;
// xApps fora da lista dividem a menor prioridade). Uma decisão é bloqueada
// quando conflita com uma decisão em vigor de um xApp de prioridade
// estritamente maior; decisões de mesma prioridade valem na ordem de chegada.
// ModeNone detecta e informa os conflitos sem bloquear nada.
//
// Conflitos implícitos são detectados depois da ação (ImCD) e não podem ser
// evitados. Com ImplicitPenalty > 0 (só em ModePriority) o CR Agent bloqueia,
// durante esse período, novas decisões dos xApps de menor prioridade
// envolvidos, nos alvos envolvidos; com 0 ele apenas registra o conflito.

package cmf

import (
	"fmt"
	"sync"
	"time"
)

// CRMode seleciona o esquema de resolução de conflitos.
type CRMode string

// Modos do CR Agent.
const (
	ModeDisabled CRMode = "disabled" // CMF desabilitado: sem detecção, tudo é permitido
	ModeNone     CRMode = "none"     // detecta e informa, nunca bloqueia
	ModePriority CRMode = "priority" // bloqueia o xApp de menor prioridade
)

// CRConfig configura o CR Agent.
type CRConfig struct {
	Mode CRMode
	// Priority lista os xApps (campo source) do mais para o menos prioritário.
	Priority []string
	// ImplicitPenalty é por quanto tempo um xApp de menor prioridade fica
	// bloqueado num alvo depois de um conflito implícito (0 desliga).
	ImplicitPenalty time.Duration
}

// Verdict é a decisão do CR Agent sobre uma mensagem de controle; é também a
// resposta JSON de /ric/v1/cmf/evaluate.
type Verdict struct {
	Allowed   bool             `json:"allowed"`             // a decisão pode ir para a RAN?
	Reason    string           `json:"reason,omitempty"`    // motivo do bloqueio
	RecordID  string           `json:"recordId,omitempty"`  // id da decisão no banco
	Conflicts []ConflictSignal `json:"conflicts,omitempty"` // conflitos detectados
}

// CRAgent é o Conflict Resolution Agent. É seguro para uso concorrente.
type CRAgent struct {
	cfg  CRConfig
	rank map[string]int // xApp -> posição na lista de prioridade (0 = maior)

	mu      sync.Mutex
	penalty map[string]time.Time // chave de penalidade -> fim da penalidade
}

// NewCRAgent cria um CR Agent. Nomes repetidos na lista de prioridade ficam
// com a primeira posição.
func NewCRAgent(cfg CRConfig) *CRAgent {
	c := &CRAgent{cfg: cfg, rank: map[string]int{}, penalty: map[string]time.Time{}}
	for i, s := range cfg.Priority {
		if _, dup := c.rank[s]; !dup {
			c.rank[s] = i
		}
	}
	return c
}

// Mode devolve o modo configurado.
func (c *CRAgent) Mode() CRMode { return c.cfg.Mode }

// rankOf devolve a posição do xApp na lista de prioridade; xApps fora da lista
// ficam depois de todos os listados (menor prioridade).
func (c *CRAgent) rankOf(source string) int {
	if r, ok := c.rank[source]; ok {
		return r
	}
	return len(c.cfg.Priority)
}

// penaltyKey identifica a penalidade de um xApp num alvo.
func penaltyKey(msg ControlMessage) string {
	return msg.Source + "|" + msg.TargetKey()
}

// Penalised informa se msg está bloqueada por uma penalidade de conflito
// implícito ainda em vigor e, nesse caso, o motivo. Penalidades vencidas são
// apagadas.
func (c *CRAgent) Penalised(msg ControlMessage, now time.Time) (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := penaltyKey(msg)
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

// Resolve decide se msg entra em vigor, dados os conflitos que DCD e ICD
// detectaram para ela. Só o modo [ModePriority] bloqueia: a mensagem é
// recusada se alguma decisão conflitante for de um xApp mais prioritário.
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

// OnImplicit trata um sinal ImCD9: em [ModePriority] com ImplicitPenalty > 0,
// penaliza todos os xApps envolvidos que não sejam o mais prioritário, nos
// alvos das suas decisões.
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
			c.penalty[penaltyKey(m)] = now.Add(c.cfg.ImplicitPenalty)
		}
	}
}
