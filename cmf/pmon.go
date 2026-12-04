// PMon (Performance Monitoring) do CMF.
//
// Segundo o artigo, o ImCD precisa de um componente que analise os dados de PM
// enviados pelos nós da RAN e detecte degradação significativa de KPI; esse
// papel é do PMon, que pode usar estatística tradicional ou IA/ML.
//
// Este PMon é a variante estatística: para cada par (nó da RAN, KPI) ele
// mantém uma linha de base por média móvel exponencial (EWMA) e marca a
// amostra cujo desvio relativo, no sentido "pior", passa de um limiar.
// Amostras degradadas não atualizam a linha de base: assim uma degradação
// persistente continua sendo informada em vez de virar o novo normal.

package cmf

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KPIDefinition diz ao PMon como ler um atributo de PM.
type KPIDefinition struct {
	// Attribute é o nome do atributo de PM em ImCD1 (ex. "AverageDLThroughputMbps").
	Attribute string `json:"attribute"`
	// KPI é o nome informado em ImCD6/ImCD9 (ex. "AverageDLThroughput"); se
	// vazio, vale Attribute.
	KPI string `json:"kpi"`
	// HigherIsBetter é true para KPIs do tipo vazão e false para KPIs do tipo
	// falha ou latência.
	HigherIsBetter bool `json:"higherIsBetter"`
}

// PMonConfig ajusta o detector de degradação.
type PMonConfig struct {
	KPIs []KPIDefinition
	// DegradationThreshold é o desvio relativo, no sentido pior, considerado
	// significativo; 0.1 = 10 %.
	DegradationThreshold float64
	// WarmupSamples é o número de amostras usadas para formar a linha de base
	// antes que qualquer degradação possa ser sinalizada.
	WarmupSamples int
	// EWMAAlpha é o peso de uma amostra nova (não degradada) na linha de base.
	EWMAAlpha float64
}

// DefaultKPIs são os KPIs do template de PM de referência (ImCD1), com os nomes
// de ImCD6/ImCD9, mais a satisfação média dos UEs por célula do cenário NORI.
func DefaultKPIs() []KPIDefinition {
	return []KPIDefinition{
		{Attribute: "AverageDLThroughputMbps", KPI: "AverageDLThroughput", HigherIsBetter: true},
		{Attribute: "AverageULThroughputMbps", KPI: "AverageULThroughput", HigherIsBetter: true},
		{Attribute: "QoS.MeanUeSatisfactionPermille", KPI: "MeanUeSatisfaction", HigherIsBetter: true},
	}
}

// baseline é a linha de base de um par (nó, atributo).
type baseline struct {
	samples int     // amostras já incorporadas
	value   float64 // média (durante o aquecimento) ou EWMA
}

// PMon é o componente de monitoração de desempenho. É seguro para uso concorrente.
type PMon struct {
	cfg  PMonConfig
	kpis map[string]KPIDefinition // atributo -> definição

	mu        sync.Mutex
	baselines map[string]*baseline // "<nó>\x00<atributo>" -> linha de base
}

// NewPMon cria um PMon para os KPIs de cfg.
func NewPMon(cfg PMonConfig) *PMon {
	p := &PMon{cfg: cfg, kpis: map[string]KPIDefinition{}, baselines: map[string]*baseline{}}
	for _, k := range cfg.KPIs {
		if k.KPI == "" {
			k.KPI = k.Attribute
		}
		p.kpis[k.Attribute] = k
	}
	return p
}

// Analyse processa um relatório de PM (ImCD1) e devolve as degradações de KPI
// que ele contém. Atributos que não são KPIs configurados, ou cujo valor não é
// um número finito, são ignorados. O instante de cada degradação é o timestamp
// do relatório; se ele não puder ser lido, vale now.
func (p *PMon) Analyse(pm PMData, now time.Time) []Degradation {
	at := now
	if t, err := ParseTimestamp(pm.Event.Timestamp); err == nil {
		at = t
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Degradation
	for _, attr := range pm.Event.Data.Attributes {
		def, ok := p.kpis[attr.Name]
		if !ok {
			continue
		}
		v, ok := parseFinite(attr.Value)
		if !ok {
			continue
		}
		b := p.baselineOf(pm.Source.ID, attr.Name)
		if deg, degraded := p.observe(b, def, v); degraded {
			deg.SourceID, deg.Attribute, deg.Time = pm.Source.ID, attr.Name, at
			out = append(out, deg)
		}
	}
	return out
}

// parseFinite converte o texto em número, rejeitando NaN e infinito.
func parseFinite(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// baselineOf devolve (criando se preciso) a linha de base de (nó, atributo);
// p.mu deve estar travado.
func (p *PMon) baselineOf(node, attribute string) *baseline {
	key := node + "\x00" + attribute
	b, ok := p.baselines[key]
	if !ok {
		b = &baseline{}
		p.baselines[key] = b
	}
	return b
}

// observe incorpora a amostra v à linha de base b. Durante o aquecimento a
// linha de base é a média simples das amostras; depois, uma amostra degradada
// é devolvida (sem atualizar a linha de base) e as demais atualizam a EWMA.
func (p *PMon) observe(b *baseline, def KPIDefinition, v float64) (Degradation, bool) {
	if b.samples < p.cfg.WarmupSamples || b.samples == 0 {
		b.value = (b.value*float64(b.samples) + v) / float64(b.samples+1)
		b.samples++
		return Degradation{}, false
	}
	if p.degraded(def, v, b.value) {
		return Degradation{KPI: def.KPI, Value: v, Baseline: b.value}, true
	}
	b.value = p.cfg.EWMAAlpha*v + (1-p.cfg.EWMAAlpha)*b.value
	b.samples++
	return Degradation{}, false
}

// degraded informa se v se afasta de base, no sentido pior do KPI, mais que o
// limiar relativo. Uma linha de base zero nunca indica degradação (o desvio
// relativo não é definido).
func (p *PMon) degraded(def KPIDefinition, v, base float64) bool {
	if base == 0 {
		return false
	}
	var dev float64
	if def.HigherIsBetter {
		dev = (base - v) / math.Abs(base)
	} else {
		dev = (v - base) / math.Abs(base)
	}
	return dev > p.cfg.DegradationThreshold
}
