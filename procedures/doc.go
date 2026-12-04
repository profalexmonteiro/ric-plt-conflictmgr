// Package procedures expõe a API REST do Conflict Manager (componente CM da
// Near-RT RIC). As rotas são registradas no servidor HTTP do xapp-frame (porta
// 8080, Service service-ricplt-conflictmgr-http.ricplt):
//
//	POST /ric/v1/cmf/control          mensagem de controle no formato do CMF (DCD1/ICD1)
//	POST /ric/v1/cmf/evaluate         idem, aceitando também o pedido legado
//	                                  {source, cellId, parameterId, value} dos xApps NORI
//	POST /ric/v1/cmf/pmdata           dados de PM enviados pelos nós da RAN (ImCD1)
//	GET  /ric/v1/cmf/parametergroups  definições de Parameter Group (formato ICD3)
//	PUT  /ric/v1/cmf/parametergroups  substitui as definições (lista de grupos ou tabela ICD3)
//	GET  /ric/v1/cmf/conflicts        sinais de conflito recentes (DCD5 / ICD7 / ImCD9)
//	GET  /ric/v1/cmf/tables/<tabela>  visão FetchAll de uma tabela do CMF
//	POST /ric/v1/conflictmgr/e2guidance  requisição de E2 guidance da Fase 1 (e2guidance.go)
//
// Arquivos CSV de resultados (results.go), quando habilitados:
//
//	GET  /ric/v1/cmf/results          execução atual: diretório, arquivos, linhas
//	POST /ric/v1/cmf/results/events   eventos de handover / RLF / bloqueio de chamada
//	POST /ric/v1/cmf/results/samples  disponibilidade por BS e satisfação dos usuários
//	POST /ric/v1/cmf/results/restart  fecha os arquivos e inicia uma nova execução
//
// O fluxo de controle do artigo é "toda mensagem de controle da RAN passa pelo
// componente CM, que a deixa entrar em vigor ou a bloqueia": a resposta de
// /control e /evaluate é o veredito do CR Agent ({"allowed": ...}).
//
// Toda requisição tem o corpo limitado (http.MaxBytesReader) e é validada;
// entrada inválida gera HTTP 400 e erros internos geram HTTP 500 sem detalhes
// (o detalhe vai para o log).
package procedures
