// Framework: ponto de entrada do CMF.
//
// O Framework liga o CD Agent (DCD, ICD, ImCD), o PMon e o CR Agent ao banco
// da Near-RT RIC, como na Fig. 2 de Adamczyk & Kliks (2023):
//
//   - EvaluateControl recebe cada mensagem de controle da RAN que a
//     infraestrutura de mensagens redireciona ao CMF (DCD1/ICD1), executa DCD e
//     ICD antes da ação e devolve o veredito do CR Agent: a mensagem entra em
//     vigor ou é bloqueada.
//   - HandlePMData recebe os dados de PM enviados pelos nós da RAN (ImCD1); o
//     PMon procura degradação de KPI e, quando encontra, o ImCD é executado
//     depois da ação.

package cmf

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Limites dos campos das mensagens de controle: validação defensiva da entrada
// vinda dos xApps.
const (
	maxFieldLen        = 256       // tamanho máximo, em bytes, de cada campo de texto
	maxControlTimespan = time.Hour // maior controlTimespan aceito
	maxPMAttributes    = 4096      // máximo de atributos num relatório de PM
	defaultHistorySize = 256       // sinais de conflito guardados em memória
)

// Config configura o [Framework].
type Config struct {
	// DefaultControlTimespan vale para mensagens sem controlTimespan.
	DefaultControlTimespan time.Duration
	// MaxClockSkew: um timestamp de mensagem mais distante que isso do relógio
	// do CM é trocado pelo horário de recepção (protege contra relógios de xApp
	// desajustados).
	MaxClockSkew time.Duration
	ImCD         ImCDConfig
	PMon         PMonConfig
	CR           CRConfig
	// ParameterGroups inicializa a tabela ParameterGroups quando ela está vazia.
	ParameterGroups []ParameterGroup
	// HistorySize limita a lista em memória dos sinais de conflito recentes.
	HistorySize int
}

// DefaultParameterGroups são os Parameter Groups do template de referência
// (ICD3), com o grupo da fronteira de handover estendido com os parâmetros do
// MRO usados na avaliação do artigo (histerese e time-to-trigger do handover,
// que junto com o CIO escrito pelo MLB definem a fronteira de handover).
func DefaultParameterGroups() []ParameterGroup {
	return []ParameterGroup{
		{GroupName: "CellAffectQoS", Parameters: []GroupParameter{
			{ChangeTarget: TargetCell, ParameterName: "TxPower"},
			{ChangeTarget: TargetCell, ParameterName: "ElectricalTilt"},
		}},
		{GroupName: "CellAffectHandoverBoundary", Parameters: []GroupParameter{
			{ChangeTarget: TargetCell, ParameterName: "ElectricalTilt"},
			{ChangeTarget: TargetCell, ParameterName: "HOMeasurementOffset"},
			{ChangeTarget: TargetCell, ParameterName: "TxPower"},
			{ChangeTarget: TargetCell, ParameterName: "HOHysteresis"},
			{ChangeTarget: TargetCell, ParameterName: "HOTimeToTrigger"},
		}},
	}
}

// DefaultConfig devolve uma configuração pronta para uso: timespan padrão de
// 500 ms (como nos templates), CR Agent no modo [ModeNone] e o PMon com os
// KPIs de [DefaultKPIs].
func DefaultConfig() Config {
	return Config{
		DefaultControlTimespan: 500 * time.Millisecond,
		MaxClockSkew:           time.Minute,
		ImCD: ImCDConfig{
			Retention:           10 * time.Second,
			OccurrenceWindow:    5 * time.Minute,
			OccurrenceThreshold: 2,
			MinDecisions:        2,
			NodeScoped:          true,
		},
		PMon: PMonConfig{
			KPIs:                 DefaultKPIs(),
			DegradationThreshold: 0.1,
			WarmupSamples:        5,
			EWMAAlpha:            0.2,
		},
		CR:              CRConfig{Mode: ModeNone},
		ParameterGroups: DefaultParameterGroups(),
		HistorySize:     defaultHistorySize,
	}
}

// Option personaliza um [Framework] (padrão "functional options").
type Option func(*Framework)

// WithClock troca o relógio do sistema (usado nos testes).
func WithClock(now func() time.Time) Option { return func(f *Framework) { f.now = now } }

// WithTracer registra uma função que recebe cada passo do fluxo de mensagens.
func WithTracer(t Tracer) Option { return func(f *Framework) { f.trace = t } }

// WithIDGenerator troca o gerador de identificadores de registro (testes).
func WithIDGenerator(g func() string) Option { return func(f *Framework) { f.newID = g } }

// WithSignalHandler registra uma função chamada a cada sinal de conflito
// (DCD5, ICD7, ImCD9), por exemplo para registrar em log.
func WithSignalHandler(h func(ConflictSignal)) Option { return func(f *Framework) { f.onSignal = h } }

// Framework é o componente CM da Near-RT RIC. É seguro para uso concorrente:
// a detecção é serializada por um mutex, porque ler o banco, comparar e gravar
// precisa ser uma operação atômica.
type Framework struct {
	cfg      Config
	db       Database
	now      func() time.Time
	trace    Tracer
	newID    func() string
	onSignal func(ConflictSignal)

	cd   *CDAgent
	cr   *CRAgent
	pmon *PMon

	mu      sync.Mutex // serializa a detecção (ler, comparar e gravar)
	histMu  sync.Mutex // protege history
	history []ConflictSignal
}

// ErrInvalidMessage indica entrada inválida vinda de um xApp; a API REST a
// traduz em HTTP 400.
var ErrInvalidMessage = errors.New("invalid message")

// New cria um Framework sobre o banco db e, se a tabela ParameterGroups estiver
// vazia, grava nela cfg.ParameterGroups. Devolve erro se a configuração for
// inválida (ver validateConfig) ou se o banco falhar.
func New(db Database, cfg Config, opts ...Option) (*Framework, error) {
	if db == nil {
		return nil, errors.New("nil database")
	}
	if err := validateConfig(&cfg); err != nil {
		return nil, err
	}
	f := &Framework{cfg: cfg, db: db, now: time.Now, newID: sequentialIDs()}
	for _, o := range opts {
		o(f)
	}
	f.cd = &CDAgent{db: db, now: f.now, trace: f.trace, newID: f.newID, retention: cfg.ImCD.Retention, imcd: cfg.ImCD}
	f.cr = NewCRAgent(cfg.CR)
	f.pmon = NewPMon(cfg.PMon)

	if err := f.seedParameterGroups(); err != nil {
		return nil, err
	}
	return f, nil
}

// sequentialIDs devolve um gerador de recordIds numéricos crescentes. O valor
// inicial é o horário em microssegundos, para que os ids continuem crescendo
// depois de um reinício do CM (o banco SDL sobrevive ao pod).
func sequentialIDs() func() string {
	seq := uint64(time.Now().UnixMicro())
	return func() string { return strconv.FormatUint(atomic.AddUint64(&seq, 1), 10) }
}

// seedParameterGroups grava os PGs da configuração se a tabela estiver vazia;
// PGs já configurados pela operadora são preservados.
func (f *Framework) seedParameterGroups() error {
	recs, err := f.db.FetchAll(TableParameterGroups)
	if err != nil {
		return fmt.Errorf("reading ParameterGroups: %w", err)
	}
	if len(recs) == 0 && len(f.cfg.ParameterGroups) > 0 {
		return f.SetParameterGroups(f.cfg.ParameterGroups)
	}
	return nil
}

// validateConfig rejeita configurações inválidas e completa as omitidas com
// valores seguros (modo none, limiar e decisões mínimas do ImCD, histórico).
func validateConfig(c *Config) error {
	switch c.CR.Mode {
	case ModeDisabled, ModeNone, ModePriority:
	case "":
		c.CR.Mode = ModeNone
	default:
		return fmt.Errorf("unknown CR mode %q (want disabled|none|priority)", c.CR.Mode)
	}
	if c.CR.Mode == ModePriority && len(c.CR.Priority) == 0 {
		return errors.New("CR mode priority needs a non-empty priority list")
	}
	if c.DefaultControlTimespan < 0 || c.DefaultControlTimespan > maxControlTimespan {
		return fmt.Errorf("defaultControlTimespan out of range: %v", c.DefaultControlTimespan)
	}
	if c.ImCD.OccurrenceThreshold < 1 {
		c.ImCD.OccurrenceThreshold = 1
	}
	if c.ImCD.MinDecisions < 2 {
		c.ImCD.MinDecisions = 2 // um conflito precisa de pelo menos duas decisões
	}
	if c.PMon.EWMAAlpha <= 0 || c.PMon.EWMAAlpha > 1 {
		return fmt.Errorf("pmon ewmaAlpha must be in (0,1]: %v", c.PMon.EWMAAlpha)
	}
	if c.PMon.DegradationThreshold <= 0 {
		return fmt.Errorf("pmon degradationThreshold must be > 0: %v", c.PMon.DegradationThreshold)
	}
	if c.HistorySize <= 0 {
		c.HistorySize = defaultHistorySize
	}
	return nil
}

// Mode devolve o modo do CR Agent.
func (f *Framework) Mode() CRMode { return f.cr.Mode() }

// emit envia um passo do fluxo ao Tracer, se houver.
func (f *Framework) emit(step string, msg interface{}) {
	if f.trace != nil {
		f.trace(step, msg)
	}
}

// record guarda os sinais no histórico (descartando os mais antigos acima de
// HistorySize) e os repassa ao signal handler.
func (f *Framework) record(sigs []ConflictSignal) {
	if len(sigs) == 0 {
		return
	}
	f.histMu.Lock()
	f.history = append(f.history, sigs...)
	if over := len(f.history) - f.cfg.HistorySize; over > 0 {
		f.history = append([]ConflictSignal(nil), f.history[over:]...)
	}
	f.histMu.Unlock()
	if f.onSignal != nil {
		for _, s := range sigs {
			f.onSignal(s)
		}
	}
}

// RecentSignals devolve uma cópia dos sinais de conflito recentes, do mais
// antigo para o mais novo.
func (f *Framework) RecentSignals() []ConflictSignal {
	f.histMu.Lock()
	defer f.histMu.Unlock()
	return append([]ConflictSignal(nil), f.history...)
}

// normalize valida msg e preenche os valores padrão: comando Modify, timestamp
// de recepção (ou corrigido, se o relógio do xApp estiver desajustado) e
// controlTimespan padrão.
func (f *Framework) normalize(msg ControlMessage) (ControlMessage, error) {
	if err := trimAndBoundFields(&msg); err != nil {
		return msg, err
	}
	if err := validateRequiredFields(msg); err != nil {
		return msg, err
	}
	if msg.Command == "" {
		msg.Command = CommandModify
	}
	if err := f.normalizeTimestamp(&msg); err != nil {
		return msg, err
	}
	return msg, f.normalizeTimespan(&msg)
}

// trimAndBoundFields remove espaços das pontas de cada campo de texto e
// rejeita campos maiores que maxFieldLen.
func trimAndBoundFields(msg *ControlMessage) error {
	for _, p := range []*string{&msg.Source, &msg.Command, &msg.TargetParameter, &msg.TargetValue,
		&msg.TargetCell, &msg.TargetUE, &msg.TargetBearer, &msg.Timestamp, &msg.ControlTimespan} {
		*p = strings.TrimSpace(*p)
		if len(*p) > maxFieldLen {
			return fmt.Errorf("%w: field longer than %d bytes", ErrInvalidMessage, maxFieldLen)
		}
	}
	return nil
}

// validateRequiredFields exige source, targetParameter e exatamente um alvo.
func validateRequiredFields(msg ControlMessage) error {
	if msg.Source == "" {
		return fmt.Errorf("%w: missing source", ErrInvalidMessage)
	}
	if msg.TargetParameter == "" {
		return fmt.Errorf("%w: missing targetParameter", ErrInvalidMessage)
	}
	targets := 0
	for _, t := range []string{msg.TargetCell, msg.TargetUE, msg.TargetBearer} {
		if t != "" {
			targets++
		}
	}
	if targets != 1 {
		return fmt.Errorf("%w: exactly one of targetCell, targetUE, targetBearer is required", ErrInvalidMessage)
	}
	return nil
}

// normalizeTimestamp usa o horário de recepção quando o timestamp falta ou se
// afasta mais que MaxClockSkew do relógio do CM, e reescreve o timestamp no
// formato dos templates.
func (f *Framework) normalizeTimestamp(msg *ControlMessage) error {
	now := f.now()
	if msg.Timestamp == "" {
		msg.Timestamp = FormatTimestamp(now)
		return nil
	}
	t, err := ParseTimestamp(msg.Timestamp)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	if skew := now.Sub(t); skew > f.cfg.MaxClockSkew || -skew > f.cfg.MaxClockSkew {
		t = now
	}
	msg.Timestamp = FormatTimestamp(t)
	return nil
}

// normalizeTimespan aplica o controlTimespan padrão e rejeita valores
// inválidos ou acima de maxControlTimespan.
func (f *Framework) normalizeTimespan(msg *ControlMessage) error {
	if msg.ControlTimespan == "" {
		msg.ControlTimespan = strconv.FormatInt(f.cfg.DefaultControlTimespan.Milliseconds(), 10)
	}
	d, err := msg.Timespan()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	if d > maxControlTimespan {
		return fmt.Errorf("%w: controlTimespan above %v", ErrInvalidMessage, maxControlTimespan)
	}
	return nil
}

// EvaluateControl processa uma mensagem de controle da RAN (DCD1/ICD1) e
// devolve o veredito do CR Agent.
//
// No modo [ModeDisabled] ("CMF desabilitado" do artigo) toda decisão é
// permitida sem detecção. Nos demais modos a mensagem passa pelo DCD e pelo
// ICD; os sinais encontrados vão para o CR Agent, que decide. Uma decisão
// bloqueada é apagada das tabelas "Recently changed", porque nunca chegou à RAN.
func (f *Framework) EvaluateControl(msg ControlMessage) (Verdict, error) {
	msg, err := f.normalize(msg)
	if err != nil {
		return Verdict{}, err
	}
	if f.cr.Mode() == ModeDisabled {
		return Verdict{Allowed: true}, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	id := f.newID()
	f.emit("DCD1", msg)
	f.emit("ICD1", msg)

	signals, err := f.detectPreAction(id, msg)
	if err != nil {
		return Verdict{}, err
	}
	f.record(signals)

	v := f.resolve(msg, signals)
	v.RecordID = id
	if !v.Allowed {
		if err := f.cd.RemoveDecision(id); err != nil {
			return v, err
		}
	}
	return v, nil
}

// detectPreAction executa DCD e ICD e junta os sinais dos dois.
func (f *Framework) detectPreAction(id string, msg ControlMessage) ([]ConflictSignal, error) {
	direct, err := f.cd.DetectDirect(id, msg)
	if err != nil {
		return nil, err
	}
	indirect, err := f.cd.DetectIndirect(id, msg)
	if err != nil {
		return nil, err
	}
	return append(direct, indirect...), nil
}

// resolve consulta o CR Agent: primeiro as penalidades de conflitos implícitos
// em vigor, depois a resolução dos conflitos detectados agora.
func (f *Framework) resolve(msg ControlMessage, signals []ConflictSignal) Verdict {
	if blocked, reason := f.cr.Penalised(msg, f.now()); blocked {
		return Verdict{Allowed: false, Reason: reason, Conflicts: signals}
	}
	return f.cr.Resolve(msg, signals)
}

// HandlePMData processa um relatório de PM (ImCD1) e devolve os sinais de
// conflito implícito (ImCD9) que ele disparou. Com o CMF desabilitado ou com o
// ImCD desligado os dados são aceitos e ignorados.
func (f *Framework) HandlePMData(pm PMData) ([]ConflictSignal, error) {
	if len(pm.Source.ID) > maxFieldLen || len(pm.Event.Data.Attributes) > maxPMAttributes {
		return nil, fmt.Errorf("%w: PM data too large", ErrInvalidMessage)
	}
	if f.cr.Mode() == ModeDisabled || f.cfg.ImCD.Disabled {
		return nil, nil
	}
	f.emit("ImCD1", pm)
	degradations := f.pmon.Analyse(pm, f.now())
	if len(degradations) == 0 {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sigs, err := f.cd.DetectImplicit(pm, degradations)
	f.record(sigs)
	for _, s := range sigs {
		f.cr.OnImplicit(s, f.now())
	}
	return sigs, err
}

// ParameterGroups devolve as definições de PG gravadas no banco.
func (f *Framework) ParameterGroups() ([]ParameterGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.parameterGroupsLocked()
}

// parameterGroupsLocked é ParameterGroups para quem já tem f.mu.
func (f *Framework) parameterGroupsLocked() ([]ParameterGroup, error) {
	recs, err := f.db.FetchAll(TableParameterGroups)
	if err != nil {
		return nil, err
	}
	out := make([]ParameterGroup, 0, len(recs))
	for _, r := range recs {
		var g ParameterGroup
		if err := json.Unmarshal(r.Content, &g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// SetParameterGroups substitui as definições de PG ("configuradas manualmente
// pela operadora", segundo o artigo). Os grupos são validados antes de
// qualquer escrita: nomes não vazios e únicos, parâmetros com nome e tipo de alvo.
func (f *Framework) SetParameterGroups(groups []ParameterGroup) error {
	if err := validateParameterGroups(groups); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.clearTable(TableParameterGroups); err != nil {
		return err
	}
	for i, g := range groups {
		raw, err := json.Marshal(g)
		if err != nil {
			return err
		}
		if err := f.db.Store(TableParameterGroups, strconv.Itoa(i), raw); err != nil {
			return err
		}
	}
	return nil
}

// validateParameterGroups confere nomes, duplicidades e tamanhos dos PGs.
func validateParameterGroups(groups []ParameterGroup) error {
	seen := map[string]struct{}{}
	for _, g := range groups {
		if g.GroupName == "" || len(g.GroupName) > maxFieldLen {
			return fmt.Errorf("%w: invalid groupName", ErrInvalidMessage)
		}
		if _, dup := seen[g.GroupName]; dup {
			return fmt.Errorf("%w: duplicate group %q", ErrInvalidMessage, g.GroupName)
		}
		seen[g.GroupName] = struct{}{}
		for _, p := range g.Parameters {
			if p.ParameterName == "" || p.ChangeTarget == "" || len(p.ParameterName) > maxFieldLen || len(p.ChangeTarget) > maxFieldLen {
				return fmt.Errorf("%w: invalid parameter in group %q", ErrInvalidMessage, g.GroupName)
			}
		}
	}
	return nil
}

// clearTable apaga todos os registros de uma tabela; f.mu deve estar travado.
func (f *Framework) clearTable(table string) error {
	old, err := f.db.FetchAll(table)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(old))
	for _, r := range old {
		ids = append(ids, r.RecordID)
	}
	return f.db.Remove(table, ids...)
}

// Table devolve o conteúdo atual de uma tabela do CMF, no formato das
// respostas FetchAll do artigo (DCD4, ICD3, ICD6, ImCD8). Nome de tabela
// desconhecido é [ErrInvalidMessage].
func (f *Framework) Table(name string) (TableData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch name {
	case TableRecentlyChangedParameters, TableParameterGroups:
		return f.rawTable(name)
	case TableRecentlyChangedParameterGroups:
		return f.groupChangesTable()
	case TableRANKPIDegradationOccurences:
		return f.occurrencesTable()
	}
	return TableData{}, fmt.Errorf("%w: unknown table %q", ErrInvalidMessage, name)
}

// rawTable devolve os registros da tabela como estão gravados.
func (f *Framework) rawTable(name string) (TableData, error) {
	recs, err := f.db.FetchAll(name)
	if err != nil {
		return TableData{}, err
	}
	return f.cd.tableData(name, recs), nil
}

// groupChangesTable devolve RecentlyChangedParameterGroups na visão por grupo
// de ICD6. Registros que não decodificam são omitidos.
func (f *Framework) groupChangesTable() (TableData, error) {
	recs, err := f.db.FetchAll(TableRecentlyChangedParameterGroups)
	if err != nil {
		return TableData{}, err
	}
	groups, err := f.parameterGroupsLocked()
	if err != nil {
		return TableData{}, err
	}
	var changes []groupChange
	for _, r := range recs {
		var c ChangedParameterGroups
		if json.Unmarshal(r.Content, &c) != nil {
			continue
		}
		for _, g := range c.ChangedParameterGroups {
			at, _ := g.Message.Time()
			changes = append(changes, groupChange{recordID: r.RecordID, group: g.GroupName, msg: g.Message, at: at})
		}
	}
	return f.cd.tableData(TableRecentlyChangedParameterGroups, groupView(changes, groups)), nil
}

// occurrencesTable devolve RANKPIDegradationOccurences na visão de ImCD8.
// Registros que não decodificam são omitidos.
func (f *Framework) occurrencesTable() (TableData, error) {
	recs, err := f.db.FetchAll(TableRANKPIDegradationOccurences)
	if err != nil {
		return TableData{}, err
	}
	view := make([]Record, 0, len(recs))
	for _, r := range recs {
		var s KPIDegradationStored
		if json.Unmarshal(r.Content, &s) != nil {
			continue
		}
		raw, _ := json.Marshal(s.record())
		view = append(view, Record{RecordID: r.RecordID, Content: raw})
	}
	return f.cd.tableData(TableRANKPIDegradationOccurences, view), nil
}
