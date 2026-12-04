// CD Agent (Conflict Detection) do CMF.
//
// Implementa as três partes lógicas do CD Agent definidas por Adamczyk &
// Kliks (IEEE ComMag, dez. 2023):
//
//   - DCD (Direct Conflict Detection), antes da ação, Fig. 3: cada nova
//     mensagem de controle é gravada no banco e comparada com todas as decisões
//     de xApps em vigor; se alguma tem o mesmo alvo e altera o mesmo parâmetro,
//     os dados das decisões conflitantes vão para o CR Agent.
//
//   - ICD (Indirect Conflict Detection), antes da ação, Fig. 3: mapeia o
//     parâmetro alterado nos Parameter Groups (PGs) predefinidos e procura, em
//     "Recently changed Parameter Groups", decisões de outros xApps sobre outro
//     parâmetro do mesmo grupo e do mesmo alvo.
//
//   - ImCD (Implicit Conflict Detection), depois da ação, Fig. 4: disparado
//     pelo PMon quando um KPI da RAN degrada, verifica quais parâmetros ou PGs
//     foram alterados recentemente por muitas mensagens de controle, usando só
//     os dados que DCD e ICD já guardaram no banco. As ocorrências correlacionadas
//     são registradas; quando um contador ultrapassa o limiar, o CD Agent informa
//     o conflito ao CR Agent e apaga as ocorrências relacionadas.
//
// Toda mensagem trocada com o banco e com o CR Agent é emitida para o Tracer
// com o rótulo do passo correspondente das Figs. 3 e 4.

package cmf

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Tracer recebe cada passo do fluxo de mensagens do CMF: o rótulo do passo
// (por exemplo "DCD2") e a mensagem trocada naquele passo.
type Tracer func(step string, message interface{})

// ImCDConfig ajusta a detecção de conflitos implícitos.
type ImCDConfig struct {
	// Disabled desliga o ImCD: os dados de PM são aceitos e ignorados (sem
	// análise do PMon e sem sinal ImCD). A avaliação do artigo usa só DCD e
	// ICD ("ImCD is not applicable in the considered scenario").
	Disabled bool
	// Retention é quanto tempo uma mensagem de controle continua nas tabelas
	// "Recently changed" depois de vencido o seu controlTimespan, para que dados
	// de PM que cheguem com atraso ainda possam ser correlacionados com ela.
	// Uma decisão é correlacionada com uma degradação de KPI quando estava em
	// vigor no instante da degradação (timestamp <= t <= timestamp +
	// controlTimespan), como nas mensagens de referência ImCD6/ImCD8.
	Retention time.Duration
	// OccurrenceWindow limita por quanto tempo uma ocorrência de degradação de
	// KPI fica em RANKPIDegradationOccurences.
	OccurrenceWindow time.Duration
	// OccurrenceThreshold é o valor do contador de ocorrências que dispara ImCD9.
	OccurrenceThreshold int
	// MinDecisions é o número de mensagens de controle recentes sobre o mesmo
	// parâmetro ou PG (de pelo menos dois xApps diferentes) a partir do qual o
	// parâmetro conta como "alterado por muitas mensagens".
	MinDecisions int
	// NodeScoped restringe a correlação aos alvos do nó da RAN que enviou os
	// dados de PM: o próprio nó, ou o id do nó seguido de um separador (dados
	// de PM do nó "000-000-000" correlacionam com decisões sobre a célula
	// "000-000-000-000001"). Com false, toda decisão recente é considerada.
	NodeScoped bool
}

// belongsToNode informa se o alvo de controle target é o próprio nó node ou
// uma das suas células, isto é, o id do nó seguido de um separador
// ("000-000-000" é dono de "000-000-000-000001"). Um simples prefixo não basta:
// o nó "1" não é dono da célula "12" (no cenário NORI cada célula é um nó E2).
func belongsToNode(target, node string) bool {
	if target == node {
		return true
	}
	if !strings.HasPrefix(target, node) {
		return false
	}
	switch target[len(node)] {
	case '-', ':', '.', '/', '_':
		return true
	}
	return false
}

// Degradation é uma degradação de KPI da RAN que o PMon informa ao ImCD.
type Degradation struct {
	SourceID  string    // nó da RAN que enviou os dados de PM
	Attribute string    // nome do atributo de PM (ex. "AverageDLThroughputMbps")
	KPI       string    // nome do KPI usado em ImCD6/ImCD9 (ex. "AverageDLThroughput")
	Time      time.Time // instante da amostra degradada
	Value     float64   // valor observado
	Baseline  float64   // linha de base do PMon no momento da amostra
}

// storedDecision é um registro de RecentlyChangedParameters já decodificado.
type storedDecision struct {
	recordID string
	msg      ControlMessage
	at       time.Time // instante da decisão (timestamp da mensagem)
}

// groupChange é uma entrada de RecentlyChangedParameterGroups, achatada: uma
// por grupo em que a mensagem foi anotada.
type groupChange struct {
	recordID string
	group    string
	msg      ControlMessage
	at       time.Time
}

// CDAgent é o Conflict Detection Agent. Não é seguro para uso concorrente:
// o [Framework] serializa as chamadas.
type CDAgent struct {
	db        Database
	now       func() time.Time
	trace     Tracer
	newID     func() string
	retention time.Duration // tempo extra, após o controlTimespan, para a correlação do ImCD
	imcd      ImCDConfig
}

// emit envia um passo do fluxo ao Tracer, se houver.
func (a *CDAgent) emit(step string, msg interface{}) {
	if a.trace != nil {
		a.trace(step, msg)
	}
}

// fetchAll lê uma tabela inteira, emitindo o pedido FetchAll com o rótulo step.
func (a *CDAgent) fetchAll(step, table string) ([]Record, error) {
	a.emit(step, FetchAllRequest{Command: CommandFetchAll, Table: table})
	recs, err := a.db.FetchAll(table)
	if err != nil {
		return nil, fmt.Errorf("FetchAll %s: %w", table, err)
	}
	return recs, nil
}

// store grava content na tabela e emite o pedido Store com o rótulo step.
// traceID decide se o recordId aparece na mensagem emitida (os templates de
// ICD4 e ImCD6 não o incluem).
func (a *CDAgent) store(step, table, recordID string, content interface{}, traceID bool) error {
	raw, err := json.Marshal(content)
	if err != nil {
		return err
	}
	req := StoreRequest{Command: CommandStore, Table: table, Content: raw}
	if traceID {
		req.RecordID = recordID
	}
	a.emit(step, req)
	if err := a.db.Store(table, recordID, raw); err != nil {
		return fmt.Errorf("Store %s/%s: %w", table, recordID, err)
	}
	return nil
}

// tableData monta a resposta de um FetchAll, com o horário atual. Uma lista
// nula vira lista vazia, para o JSON trazer "records": [].
func (a *CDAgent) tableData(table string, records []Record) TableData {
	if records == nil {
		records = []Record{}
	}
	return TableData{Table: table, Timestamp: FormatTimestamp(a.now()), Records: records}
}

// decisionExpired informa se a decisão msg já pode sair das tabelas "Recently
// changed": venceu o controlTimespan e o período de retenção do ImCD.
// Mensagens com timestamp ou timespan inválido também contam como vencidas.
// Devolve ainda o instante da decisão.
func (a *CDAgent) decisionExpired(msg ControlMessage, now time.Time) (expired bool, at time.Time) {
	at, errT := msg.Time()
	span, errD := msg.Timespan()
	if errT != nil || errD != nil {
		return true, at
	}
	return now.After(at.Add(span + a.retention)), at
}

// recentDecisions lê RecentlyChangedParameters, apaga os registros vencidos
// (também de RecentlyChangedParameterGroups) e devolve os demais. fetchStep e
// dataStep são os rótulos do pedido e da resposta (DCD3/DCD4 ou ImCD2/ImCD3).
func (a *CDAgent) recentDecisions(fetchStep, dataStep string) ([]storedDecision, error) {
	recs, err := a.fetchAll(fetchStep, TableRecentlyChangedParameters)
	if err != nil {
		return nil, err
	}
	now := a.now()
	var kept []Record
	var stale []string
	var decisions []storedDecision
	for _, r := range recs {
		var m ControlMessage
		if err := json.Unmarshal(r.Content, &m); err != nil {
			stale = append(stale, r.RecordID)
			continue
		}
		expired, at := a.decisionExpired(m, now)
		if expired {
			stale = append(stale, r.RecordID)
			continue
		}
		kept = append(kept, r)
		decisions = append(decisions, storedDecision{recordID: r.RecordID, msg: m, at: at})
	}
	a.emit(dataStep, a.tableData(TableRecentlyChangedParameters, kept))
	if err := a.removeDecisions(stale...); err != nil {
		return nil, err
	}
	return decisions, nil
}

// removeDecisions apaga decisões das duas tabelas "Recently changed"; o
// registro de um grupo usa o mesmo recordId da mensagem.
func (a *CDAgent) removeDecisions(recordIDs ...string) error {
	if len(recordIDs) == 0 {
		return nil
	}
	if err := a.db.Remove(TableRecentlyChangedParameters, recordIDs...); err != nil {
		return err
	}
	return a.db.Remove(TableRecentlyChangedParameterGroups, recordIDs...)
}

// RemoveDecision apaga uma mensagem de controle das tabelas "Recently changed",
// para que uma decisão bloqueada pelo CR Agent nunca seja considerada em
// vigor (ela não chegou à RAN).
func (a *CDAgent) RemoveDecision(recordID string) error {
	return a.removeDecisions(recordID)
}

// parameterGroups lê as definições de Parameter Group (ICD2/ICD3, ImCD4/ImCD5).
func (a *CDAgent) parameterGroups(fetchStep, dataStep string) ([]ParameterGroup, error) {
	recs, err := a.fetchAll(fetchStep, TableParameterGroups)
	if err != nil {
		return nil, err
	}
	a.emit(dataStep, a.tableData(TableParameterGroups, recs))
	groups := make([]ParameterGroup, 0, len(recs))
	for _, r := range recs {
		var g ParameterGroup
		if err := json.Unmarshal(r.Content, &g); err != nil {
			return nil, fmt.Errorf("ParameterGroups record %s: %w", r.RecordID, err)
		}
		groups = append(groups, g)
	}
	return groups, nil
}

// sortByTime ordena as decisões da mais antiga para a mais nova; empates são
// desfeitos pelo recordId, para a ordem ser determinística.
func sortByTime(ds []storedDecision) {
	sort.SliceStable(ds, func(i, j int) bool {
		if ds[i].at.Equal(ds[j].at) {
			return ds[i].recordID < ds[j].recordID
		}
		return ds[i].at.Before(ds[j].at)
	})
}

// sortByTimeDesc ordena da mais nova para a mais antiga (ordem de ImCD6/8/9).
func sortByTimeDesc(ds []storedDecision) {
	sortByTime(ds)
	for i, j := 0, len(ds)-1; i < j; i, j = i+1, j-1 {
		ds[i], ds[j] = ds[j], ds[i]
	}
}

// decisionsOf converte decisões armazenadas no formato de DCD5/ICD7.
func decisionsOf(ds []storedDecision) []Decision {
	out := make([]Decision, 0, len(ds))
	for _, d := range ds {
		out = append(out, Decision{Content: d.msg})
	}
	return out
}

// messagesOf extrai as mensagens de controle das decisões, na mesma ordem.
func messagesOf(ds []storedDecision) []ControlMessage {
	out := make([]ControlMessage, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.msg)
	}
	return out
}

// preActionSignal monta o sinal DCD5 ou ICD7: as decisões conflitantes mais a
// própria mensagem nova, em ordem cronológica.
func preActionSignal(source, conflictType, group string, conflicting []storedDecision,
	recordID string, msg ControlMessage, now time.Time) ConflictSignal {
	self := storedDecision{recordID: recordID, msg: msg}
	self.at, _ = msg.Time()
	all := append(conflicting, self)
	sortByTime(all)
	return ConflictSignal{
		Source:       source,
		Command:      CommandNotify,
		ConflictType: conflictType,
		Timestamp:    FormatTimestamp(now),
		GroupName:    group,
		Decisions:    decisionsOf(all),
	}
}

// DetectDirect executa o DCD para uma nova mensagem de controle (passos
// DCD2..DCD5; o DCD1 é a própria mensagem, emitida pelo [Framework]).
//
// Há conflito direto quando outra decisão em vigor, de outro xApp, tem o
// mesmo alvo e o mesmo parâmetro.
func (a *CDAgent) DetectDirect(recordID string, msg ControlMessage) ([]ConflictSignal, error) {
	// DCD2: toda mensagem nova é gravada no banco antes da comparação.
	if err := a.store("DCD2", TableRecentlyChangedParameters, recordID, msg, true); err != nil {
		return nil, err
	}
	// DCD3/DCD4: leitura de todos os parâmetros alterados recentemente.
	all, err := a.recentDecisions("DCD3", "DCD4")
	if err != nil {
		return nil, err
	}
	now := a.now()
	var conflicting []storedDecision
	for _, d := range all {
		if d.recordID == recordID || d.msg.Source == msg.Source {
			continue // conflito é sempre entre decisões de xApps diferentes
		}
		if !d.msg.EffectiveAt(now) {
			continue // só decisões em vigor
		}
		if d.msg.TargetKey() == msg.TargetKey() && d.msg.TargetParameter == msg.TargetParameter {
			conflicting = append(conflicting, d)
		}
	}
	if len(conflicting) == 0 {
		return nil, nil
	}
	// DCD5: notificação ao CR Agent.
	sig := preActionSignal(SourceDCD, ConflictDirect, "", conflicting, recordID, msg, now)
	a.emit("DCD5", sig)
	return []ConflictSignal{sig}, nil
}

// DetectIndirect executa o ICD para uma nova mensagem de controle (passos
// ICD2..ICD7).
//
// Há conflito indireto quando outra decisão em vigor, de outro xApp e sobre o
// mesmo alvo, altera um parâmetro diferente que pertence ao mesmo PG. O mesmo
// parâmetro é conflito direto e fica com o DCD. Um sinal ICD7 é emitido por
// grupo com conflito.
func (a *CDAgent) DetectIndirect(recordID string, msg ControlMessage) ([]ConflictSignal, error) {
	// ICD2/ICD3: leitura das definições de Parameter Group.
	groups, err := a.parameterGroups("ICD2", "ICD3")
	if err != nil {
		return nil, err
	}
	noted := notedGroups(groups, msg)
	if len(noted.ChangedParameterGroups) == 0 {
		return nil, nil // o parâmetro não pertence a nenhum PG conhecido
	}
	// ICD4: anota a mensagem nos PGs a que o parâmetro pertence.
	if err := a.store("ICD4", TableRecentlyChangedParameterGroups, recordID, noted, false); err != nil {
		return nil, err
	}
	// ICD5/ICD6: leitura dos PGs alterados recentemente.
	changes, err := a.groupChanges("ICD5", "ICD6", groups)
	if err != nil {
		return nil, err
	}

	now := a.now()
	var signals []ConflictSignal
	for _, ng := range noted.ChangedParameterGroups {
		conflicting := indirectConflicts(changes, ng.GroupName, recordID, msg, now)
		if len(conflicting) == 0 {
			continue
		}
		// ICD7: notificação ao CR Agent, uma por grupo.
		sig := preActionSignal(SourceICD, ConflictIndirect, ng.GroupName, conflicting, recordID, msg, now)
		a.emit("ICD7", sig)
		signals = append(signals, sig)
	}
	return signals, nil
}

// notedGroups devolve os PGs que contêm o parâmetro alterado por msg, já no
// formato gravado por ICD4.
func notedGroups(groups []ParameterGroup, msg ControlMessage) ChangedParameterGroups {
	kind, _ := msg.Target()
	var noted ChangedParameterGroups
	for _, g := range groups {
		if g.Contains(kind, msg.TargetParameter) {
			noted.ChangedParameterGroups = append(noted.ChangedParameterGroups,
				ChangedParameterGroup{GroupName: g.GroupName, Message: msg})
		}
	}
	return noted
}

// indirectConflicts seleciona, entre as alterações recentes do grupo group,
// as decisões em vigor de outros xApps sobre o mesmo alvo e outro parâmetro.
func indirectConflicts(changes []groupChange, group, recordID string, msg ControlMessage, now time.Time) []storedDecision {
	var conflicting []storedDecision
	for _, c := range changes {
		if c.group != group || c.recordID == recordID || c.msg.Source == msg.Source {
			continue
		}
		if !c.msg.EffectiveAt(now) || c.msg.TargetKey() != msg.TargetKey() {
			continue
		}
		if c.msg.TargetParameter == msg.TargetParameter {
			continue // mesmo parâmetro: conflito direto, informado pelo DCD
		}
		conflicting = append(conflicting, storedDecision{recordID: c.recordID, msg: c.msg, at: c.at})
	}
	return conflicting
}

// groupChanges lê RecentlyChangedParameterGroups, apaga os registros vencidos
// e emite a visão por grupo de ICD6. Um registro é vencido quando qualquer uma
// das suas mensagens está vencida.
func (a *CDAgent) groupChanges(fetchStep, dataStep string, groups []ParameterGroup) ([]groupChange, error) {
	recs, err := a.fetchAll(fetchStep, TableRecentlyChangedParameterGroups)
	if err != nil {
		return nil, err
	}
	now := a.now()
	var changes []groupChange
	var stale []string
	for _, r := range recs {
		recordChanges, ok := a.liveGroupChanges(r, now)
		if !ok {
			stale = append(stale, r.RecordID)
			continue
		}
		changes = append(changes, recordChanges...)
	}
	if len(stale) > 0 {
		if err := a.db.Remove(TableRecentlyChangedParameterGroups, stale...); err != nil {
			return nil, err
		}
	}
	a.emit(dataStep, a.tableData(TableRecentlyChangedParameterGroups, groupView(changes, groups)))
	return changes, nil
}

// liveGroupChanges decodifica um registro de RecentlyChangedParameterGroups.
// ok é false quando o registro é inválido ou está vencido.
func (a *CDAgent) liveGroupChanges(r Record, now time.Time) (changes []groupChange, ok bool) {
	var c ChangedParameterGroups
	if err := json.Unmarshal(r.Content, &c); err != nil {
		return nil, false
	}
	for _, g := range c.ChangedParameterGroups {
		expired, at := a.decisionExpired(g.Message, now)
		if expired {
			return nil, false
		}
		changes = append(changes, groupChange{recordID: r.RecordID, group: g.GroupName, msg: g.Message, at: at})
	}
	return changes, true
}

// groupView converte as alterações achatadas em registros de ICD6
// ({"groupName": ..., "messages": [...]}): um registro por grupo, na ordem
// das definições de PG (grupos desconhecidos vêm depois, em ordem alfabética),
// com as mensagens da mais nova para a mais antiga.
func groupView(changes []groupChange, groups []ParameterGroup) []Record {
	byGroup := map[string][]groupChange{}
	for _, c := range changes {
		byGroup[c.group] = append(byGroup[c.group], c)
	}

	recs := make([]Record, 0, len(byGroup))
	for i, g := range groupOrder(byGroup, groups) {
		cs := byGroup[g]
		sort.SliceStable(cs, func(x, y int) bool { return cs[x].at.After(cs[y].at) })
		v := ParameterGroupChanges{GroupName: g}
		for _, c := range cs {
			v.Messages = append(v.Messages, c.msg)
		}
		raw, _ := json.Marshal(v)
		recs = append(recs, Record{RecordID: fmt.Sprint(i), Content: raw})
	}
	return recs
}

// groupOrder devolve os nomes de byGroup na ordem das definições de PG,
// seguidos dos grupos que não estão nas definições, em ordem alfabética.
func groupOrder(byGroup map[string][]groupChange, groups []ParameterGroup) []string {
	order := make([]string, 0, len(byGroup))
	known := map[string]bool{}
	for _, g := range groups {
		if _, ok := byGroup[g.GroupName]; ok && !known[g.GroupName] {
			order = append(order, g.GroupName)
			known[g.GroupName] = true
		}
	}
	var rest []string
	for g := range byGroup {
		if !known[g] {
			rest = append(rest, g)
		}
	}
	sort.Strings(rest)
	return append(order, rest...)
}

// DetectImplicit executa o ImCD para as degradações de KPI que o PMon achou
// num relatório de PM (passos ImCD2..ImCD9; o ImCD1 são os dados de PM,
// emitidos pelo [Framework]). Devolve um sinal ImCD9 por limiar ultrapassado.
func (a *CDAgent) DetectImplicit(pm PMData, degradations []Degradation) ([]ConflictSignal, error) {
	var signals []ConflictSignal
	for _, deg := range degradations {
		sig, err := a.detectImplicitOne(pm, deg)
		if err != nil {
			return signals, err
		}
		if sig != nil {
			signals = append(signals, *sig)
		}
	}
	return signals, nil
}

// occurrence é um registro de RANKPIDegradationOccurences decodificado.
type occurrence struct {
	id string
	v  KPIDegradationRecord
	at time.Time
}

// detectImplicitOne trata uma degradação: correlaciona com as decisões em
// vigor, registra a ocorrência e, se o contador de ocorrências iguais chegou
// ao limiar, devolve o sinal ImCD9.
func (a *CDAgent) detectImplicitOne(pm PMData, deg Degradation) (*ConflictSignal, error) {
	// ImCD2/ImCD3: dados capturados pelo DCD.
	all, err := a.recentDecisions("ImCD2", "ImCD3")
	if err != nil {
		return nil, err
	}
	// ImCD4/ImCD5: definições de PG (capturadas para o ICD).
	groups, err := a.parameterGroups("ImCD4", "ImCD5")
	if err != nil {
		return nil, err
	}

	correlated := a.correlate(a.decisionsInEffect(all, pm, deg), groups)
	if len(correlated) == 0 {
		return nil, nil // nenhuma correlação com decisões de controle recentes
	}
	msgs := messagesOf(correlated)

	// ImCD6: registra a ocorrência.
	stored := KPIDegradationStored{
		KPI:       deg.KPI,
		Timestamp: FormatTimestamp(deg.Time),
		Message:   KPIDegradationMessage{ConflictingDecisions: msgs},
	}
	if err := a.store("ImCD6", TableRANKPIDegradationOccurences, a.newID(), stored, false); err != nil {
		return nil, err
	}

	// ImCD7/ImCD8: todas as ocorrências de degradação de KPI.
	occs, err := a.occurrences()
	if err != nil {
		return nil, err
	}

	matching := matchingOccurrences(occs, deg.KPI, signature(msgs))
	if len(matching) < a.imcd.OccurrenceThreshold {
		return nil, nil
	}
	return a.reportImplicit(deg.KPI, matching)
}

// decisionsInEffect filtra as decisões que estavam em vigor no instante da
// degradação e, com NodeScoped, que têm como alvo o nó que enviou os dados de PM.
func (a *CDAgent) decisionsInEffect(all []storedDecision, pm PMData, deg Degradation) []storedDecision {
	var inEffect []storedDecision
	for _, d := range all {
		if !d.msg.EffectiveAt(deg.Time) {
			continue
		}
		if a.imcd.NodeScoped && pm.Source.ID != "" {
			_, id := d.msg.Target()
			if !belongsToNode(id, pm.Source.ID) {
				continue
			}
		}
		inEffect = append(inEffect, d)
	}
	return inEffect
}

// correlate responde à pergunta do ImCD: quais parâmetros e/ou PGs foram
// alterados recentemente por muitas mensagens de controle? Agrupa as decisões
// por parâmetro e por PG e seleciona os grupos com pelo menos MinDecisions
// decisões de pelo menos dois xApps. Devolve as decisões selecionadas da mais
// nova para a mais antiga, como em ImCD6/ImCD8/ImCD9.
func (a *CDAgent) correlate(decisions []storedDecision, groups []ParameterGroup) []storedDecision {
	buckets := map[string][]storedDecision{}
	for _, d := range decisions {
		kind, _ := d.msg.Target()
		paramKey := "P:" + kind + ":" + d.msg.TargetParameter
		buckets[paramKey] = append(buckets[paramKey], d)
		for _, g := range groups {
			if g.Contains(kind, d.msg.TargetParameter) {
				groupKey := "G:" + g.GroupName
				buckets[groupKey] = append(buckets[groupKey], d)
			}
		}
	}

	selected := map[string]storedDecision{}
	for _, ds := range buckets {
		if len(ds) >= a.imcd.MinDecisions && distinctSources(ds) >= 2 {
			for _, d := range ds {
				selected[d.recordID] = d
			}
		}
	}

	correlated := make([]storedDecision, 0, len(selected))
	for _, d := range selected {
		correlated = append(correlated, d)
	}
	sortByTimeDesc(correlated)
	return correlated
}

// distinctSources conta os xApps diferentes entre as decisões.
func distinctSources(ds []storedDecision) int {
	sources := map[string]struct{}{}
	for _, d := range ds {
		sources[d.msg.Source] = struct{}{}
	}
	return len(sources)
}

// occurrences lê RANKPIDegradationOccurences (ImCD7), apaga os registros
// inválidos ou mais antigos que OccurrenceWindow e emite a visão de ImCD8,
// da ocorrência mais nova para a mais antiga.
func (a *CDAgent) occurrences() ([]occurrence, error) {
	recs, err := a.fetchAll("ImCD7", TableRANKPIDegradationOccurences)
	if err != nil {
		return nil, err
	}
	now := a.now()
	var occs []occurrence
	var stale []string
	for _, r := range recs {
		var s KPIDegradationStored
		if err := json.Unmarshal(r.Content, &s); err != nil {
			stale = append(stale, r.RecordID)
			continue
		}
		at, err := ParseTimestamp(s.Timestamp)
		if err != nil || now.Sub(at) > a.imcd.OccurrenceWindow {
			stale = append(stale, r.RecordID)
			continue
		}
		occs = append(occs, occurrence{id: r.RecordID, v: s.record(), at: at})
	}
	sort.SliceStable(occs, func(i, j int) bool { return occs[i].at.After(occs[j].at) })
	if len(stale) > 0 {
		if err := a.db.Remove(TableRANKPIDegradationOccurences, stale...); err != nil {
			return nil, err
		}
	}

	var view []Record
	for _, o := range occs {
		raw, _ := json.Marshal(o.v)
		view = append(view, Record{RecordID: o.id, Content: raw})
	}
	a.emit("ImCD8", a.tableData(TableRANKPIDegradationOccurences, view))
	return occs, nil
}

// matchingOccurrences é o contador do ImCD: as ocorrências do mesmo KPI
// correlacionadas com as mesmas decisões de xApp (mesma assinatura).
func matchingOccurrences(occs []occurrence, kpi, sig string) []occurrence {
	var matching []occurrence
	for _, o := range occs {
		if o.v.KPI == kpi && signature(o.v.ConflictingDecisions) == sig {
			matching = append(matching, o)
		}
	}
	return matching
}

// reportImplicit emite o sinal ImCD9 (limiar ultrapassado) e apaga as
// ocorrências relacionadas ao conflito informado.
func (a *CDAgent) reportImplicit(kpi string, matching []occurrence) (*ConflictSignal, error) {
	sig := ConflictSignal{
		Source:       SourceImCD,
		Command:      CommandNotify,
		ConflictType: ConflictImplicit,
		Timestamp:    FormatTimestamp(a.now()),
		DegradKPI:    kpi,
	}
	ids := make([]string, 0, len(matching))
	for _, o := range matching {
		sig.DegradOccurrences = append(sig.DegradOccurrences,
			DegradationOccurrence{Timestamp: o.v.Timestamp, Decisions: o.v.ConflictingDecisions})
		ids = append(ids, o.id)
	}
	a.emit("ImCD9", sig)
	if err := a.db.Remove(TableRANKPIDegradationOccurences, ids...); err != nil {
		return nil, err
	}
	return &sig, nil
}

// signature identifica um conjunto de decisões conflitantes pelos xApps e
// parâmetros envolvidos ("xApp|tipo|parâmetro" ordenados). Valores e horários
// mudam de uma ocorrência para outra e não entram na assinatura.
func signature(msgs []ControlMessage) string {
	set := map[string]struct{}{}
	for _, m := range msgs {
		kind, _ := m.Target()
		set[m.Source+"|"+kind+"|"+m.TargetParameter] = struct{}{}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ";")
}
