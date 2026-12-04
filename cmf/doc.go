// Package cmf implementa o Conflict Mitigation Framework (CMF), o componente
// CM (Conflict Management) da Near-RT RIC descrito por C. Adamczyk e A. Kliks,
// "Conflict Mitigation Framework and Conflict Detection in O-RAN Near-RT RIC",
// IEEE Communications Magazine, dez. 2023 (DOI 10.1109/MCOM.018.2200752).
//
// # Por que existe
//
// Numa Near-RT RIC vários xApps controlam a mesma rede de acesso (RAN) ao mesmo
// tempo. Cada um otimiza o seu próprio objetivo e não conhece os demais: o xApp
// de MRO (Mobility Robustness Optimization) ajusta histerese e TTT do handover,
// enquanto o xApp de MLB (Mobility Load Balancing) ajusta o CIO das células.
// Os três parâmetros movem a mesma fronteira de handover, então as decisões de
// um podem anular as do outro. O CMF observa todas as decisões antes de elas
// chegarem à RAN, detecta esses conflitos e decide quais decisões valem.
//
// # Componentes (Fig. 2 do artigo)
//
//   - CD Agent (Conflict Detection), em [CDAgent], com três detectores:
//     DCD (direto: dois xApps alteram o mesmo parâmetro do mesmo alvo),
//     ICD (indireto: parâmetros diferentes do mesmo Parameter Group) e
//     ImCD (implícito: degradação de KPI correlacionada com decisões recentes).
//   - PMon (Performance Monitoring), em [PMon]: detecta degradação de KPI nos
//     dados de PM enviados pelos nós da RAN e dispara o ImCD.
//   - CR Agent (Conflict Resolution), em [CRAgent]: decide se cada decisão
//     entra em vigor. O artigo avalia a priorização de um xApp ([ModePriority]).
//   - Banco de dados da Near-RT RIC, em [Database]: as tabelas do CMF ficam no
//     SDL (pacote sdlstore) ou em memória ([MemoryDatabase]) nos testes.
//
// # Fluxo de uma decisão
//
// [Framework.EvaluateControl] recebe a mensagem de controle de um xApp (passo
// DCD1/ICD1), executa DCD e ICD antes da ação e devolve o veredito do CR Agent
// ([Verdict]). [Framework.HandlePMData] recebe dados de PM (ImCD1) e executa o
// ImCD depois da ação. Cada mensagem trocada com o banco e com o CR Agent é
// emitida para um [Tracer] com o rótulo do passo correspondente das Figs. 3 e 4
// (DCD1..DCD5, ICD1..ICD7, ImCD1..ImCD9), o que permite comparar a execução,
// passo a passo, com os templates JSON publicados pelos autores.
//
// O pacote usa apenas a biblioteca padrão: não depende do RMR nem do SDL e pode
// ser testado isoladamente.
package cmf
