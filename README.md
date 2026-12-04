## Conflict Manager

Sumário
- Introdução
- Arquitetura
- Conflict Mitigation Framework (CMF)
- Interface REST
- Arquivos CSV de resultados
- Configuração
- Implantação na Near-RT RIC
- Estrutura de pastas do projeto
- Compilação e testes
- Documentação de referência
- Notas de projeto

## Introdução
Este módulo é o componente de Mitigação de Conflitos (CM, *Conflict Mitigation*) da Near-RT RIC.
Ele identifica decisões de controle da RAN sobrepostas ou conflitantes de vários xApps e decide
quais delas entram em vigor.

Por exemplo: um xApp MLB desloca a fronteira de handover de uma célula (CIO) para aliviar a sua
carga enquanto, ao mesmo tempo, um xApp MRO altera a histerese / o time-to-trigger da mesma célula
por causa de uma taxa alta de falhas de handover. Sem uma função de mitigação de conflitos, os
usuários na borda da célula ficam em "ping-pong" entre as células.

## Arquitetura

```mermaid
flowchart LR
    subgraph ext["Fora do CM"]
        XAPPS["xApps MRO / MLB<br/>(namespace ricxapp)"]
        RAN["RAN<br/>(ns-3 nori-cmf.cc ou coletor de KPIs)"]
        CFG[["configmap<br/>config-file.json (controls)"]]
    end

    subgraph cm["Conflict Manager (namespace ricplt)"]
        MAIN["main<br/>xapp-frame, porta 8080"]
        REST["procedures<br/>handlers REST"]

        subgraph fw["cmf.Framework (pacote cmf)"]
            CD["CD Agent<br/>DCD · ICD · ImCD"]
            PMON["PMon<br/>linha de base EWMA"]
            CR["CR Agent<br/>disabled · none · priority"]
            MSG["messages<br/>templates DCD/ICD/ImCD"]
        end

        DB{{"cmf.Database<br/>(interface)"}}
        MEM["memória<br/>db.backend = memory"]
        SDLS["sdlstore<br/>db.backend = sdl"]
        REC["csvresults.Recorder"]
    end

    REDIS[("SDL / dbaas<br/>Redis")]
    CSV[/"CSVs no nó<br/>/var/lib/conflictmgr/results"/]

    CFG --> MAIN
    MAIN --> REST
    XAPPS -- "POST /ric/v1/cmf/evaluate<br/>/ric/v1/cmf/control" --> REST
    REST -- "veredito allowed / blocked" --> XAPPS
    RAN -- "POST /ric/v1/cmf/pmdata" --> REST
    RAN -. "POST /ric/v1/cmf/results/*" .-> REST
    REST -- "EvaluateControl" --> CD
    REST -- "HandlePMData" --> PMON
    PMON -- "degradação (ImCD1)" --> CD
    CD -- "sinais de conflito<br/>DCD5 · ICD7 · ImCD9" --> CR
    CD --- MSG
    CD --> DB
    CR --> DB
    DB --> MEM
    DB --> SDLS
    SDLS --> REDIS
    REST -- "decisões permitidas<br/>(cio / hyst / ttt)" --> REC
    REST -- "eventos e amostras" --> REC
    REC --> CSV
```

- **`main`** lê a seção `controls` da configuração, abre o banco (`sdlstore` sobre o SDL da plataforma,
  ou memória para testes), cria o `cmf.Framework` e o `csvresults.Recorder` e registra as rotas REST
  no servidor HTTP do xapp-frame.
- **`procedures`** traduz HTTP em chamadas ao framework: valida o JSON (máx. 64 KiB), aceita também
  o formato legado dos xApps NORI e devolve o veredito. Quando uma decisão é permitida, informa o
  novo cio / hyst / ttt ao gravador de resultados.
- **`cmf`** é o CMF do artigo e só usa a biblioteca padrão: o CD Agent detecta (DCD e ICD antes da
  ação; ImCD depois, a partir das degradações do PMon), o CR Agent resolve e as tabelas ficam atrás
  da interface `cmf.Database`.
- **`csvresults`** grava os CSVs no layout do repositório do artigo, juntando o que o CM sabe (decisões
  em vigor, ping-pong, KPIs da rede) ao que só a RAN sabe (handovers, RLF, disponibilidade).

Fluxo de uma decisão de controle (Figs. 3 e 4 do artigo):

```mermaid
sequenceDiagram
    autonumber
    participant X as xApp (MRO ou MLB)
    participant R as procedures (REST)
    participant CD as CD Agent
    participant DB as Banco (SDL)
    participant CR as CR Agent
    participant E as e2term

    X->>R: POST /ric/v1/cmf/evaluate (mensagem DCD1)
    R->>CD: EvaluateControl
    CD->>DB: grava a decisão (DCD2)
    CD->>DB: decisões em vigor no mesmo alvo (DCD3/DCD4)
    CD->>DB: Parameter Groups e alterações recentes (ICD2..ICD6)
    CD-->>CR: conflitos diretos (DCD5) e indiretos (ICD7)
    CR-->>R: veredito: allowed ou blocked (motivo)
    Note over CR,DB: decisão bloqueada é removida das tabelas "Recently changed"
    R-->>X: {"allowed": ..., "reason": ..., "conflicts": [...]}
    alt allowed
        X->>E: RIC Control Request (E2)
    else blocked
        X-->>X: descarta a decisão
    end
```

## Conflict Mitigation Framework (CMF)
O módulo implementa o framework de C. Adamczyk e A. Kliks, *"Conflict Mitigation Framework
and Conflict Detection in O-RAN Near-RT RIC"*, IEEE Communications Magazine, dez. 2023
(DOI 10.1109/MCOM.018.2200752), com os templates de mensagem do seu material suplementar
(https://github.com/czezy/O-RAN_CMF_CM2023, `json_messages/`).

| Artigo (Fig. 2)                      | Código |
|--------------------------------------|--------|
| CD Agent - Direct Conflict Detection (DCD), pré-ação | `cmf/cdagent.go` `DetectDirect` |
| CD Agent - Indirect Conflict Detection (ICD), pré-ação | `cmf/cdagent.go` `DetectIndirect` |
| CD Agent - Implicit Conflict Detection (ImCD), pós-ação | `cmf/cdagent.go` `DetectImplicit` |
| Performance Monitoring (PMon) | `cmf/pmon.go` |
| CR Agent | `cmf/cragent.go` |
| Banco de dados da Near-RT RIC via SDL | `cmf/database.go` (interface, em memória), `sdlstore/` (SDL) |
| "Recently changed parameters" | tabela `RecentlyChangedParameters` |
| "Parameter Group definitions" | tabela `ParameterGroups` |
| "Recently changed Parameter Groups" | tabela `RecentlyChangedParameterGroups` |
| Ocorrências de degradação de KPI da RAN | tabela `RANKPIDegradationOccurences` (grafia do template) |
| Templates de mensagem | `cmf/messages.go` |

Cada passo dos fluxos de mensagens das Figs. 3 e 4 (DCD1..DCD5, ICD1..ICD7, ImCD1..ImCD9) é
emitido para um tracer com o seu rótulo. Os testes unitários reproduzem os três fluxos com as
decisões dos templates de referência e comparam cada mensagem emitida com o arquivo do template
(`cmf/testdata/json_messages`, copiado do repositório suplementar).

Lógica de detecção, como definida no artigo:
- **DCD**: toda mensagem de controle é armazenada (DCD2) e comparada com todas as decisões em vigor
  (timestamp <= agora <= timestamp + controlTimespan) de outros xApps; compartilhar o alvo do
  controle e o parâmetro é um conflito direto (DCD5).
- **ICD**: o parâmetro alvo é mapeado nos Parameter Groups (ICD2/ICD3); quando pertence a pelo
  menos um, a mensagem é anotada nesses grupos (ICD4) e comparada com as alterações recentes deles
  (ICD5/ICD6); uma decisão em vigor de outro xApp no mesmo alvo e grupo, mas em outro parâmetro, é
  um conflito indireto (ICD7). O mesmo parâmetro fica a cargo do DCD.
- **ImCD**: disparado quando o PMon sinaliza uma degradação de KPI nos dados de PM (ImCD1). Reutiliza
  os dados do DCD e do ICD (ImCD2..ImCD5), toma as decisões em vigor no instante da degradação sobre
  alvos do nó que informou os dados e mantém as que atuam sobre parâmetros / Parameter Groups
  modificados por muitas mensagens (>= `minDecisions`, de >= 2 xApps). A correlação é armazenada
  (ImCD6); quando o número de ocorrências armazenadas do mesmo KPI e do mesmo conjunto de
  xApps/parâmetros atinge `occurrenceThreshold` (ImCD7/ImCD8), o conflito implícito é sinalizado
  (ImCD9) e essas ocorrências são removidas.
  `imcd.enabled: false` desliga o ImCD (os dados de PM são aceitos e ignorados). A avaliação do
  artigo usa apenas DCD e ICD ("ImCD is not applicable in the considered scenario"), por isso o chart
  Helm `helm/conflictmgr` instala o CM com o ImCD desligado; o padrão do binário é ligado.

Resolução de conflitos (o artigo deixa em aberto e avalia a priorização):
- `disabled`: "CMF disabled", sem detecção; toda decisão entra em vigor;
- `none`: conflitos detectados e informados; toda decisão entra em vigor na ordem recebida;
- `priority`: "prioritize MRO" / "prioritize MLB" generalizado para uma lista ordenada. Uma decisão
  que conflita com uma decisão em vigor de um xApp de prioridade estritamente maior é bloqueada; as
  decisões do xApp priorizado sempre entram em vigor. Uma decisão bloqueada é removida das tabelas
  "Recently changed", já que nunca chega à RAN.
- conflitos implícitos não podem ser evitados (pós-ação); com `implicitPenaltyMs` > 0 os xApps de
  menor prioridade envolvidos ficam bloqueados nos alvos envolvidos durante esse período.

## Interface REST
Servida na porta `http` do xapp-frame (padrão 8080).

| Método | Caminho | Corpo | Resposta |
|--------|---------|-------|----------|
| POST | `/ric/v1/cmf/control` | mensagem de controle (DCD1) | veredito |
| POST | `/ric/v1/cmf/evaluate` | mensagem de controle, ou `{"source","cellId","parameterId","value"}` | veredito |
| POST | `/ric/v1/cmf/pmdata` | dados de PM (ImCD1) | `{"conflicts": [ImCD9...]}` |
| GET / PUT | `/ric/v1/cmf/parametergroups` | lista de grupos ou tabela ICD3 | tabela ICD3 |
| GET | `/ric/v1/cmf/conflicts` | | sinais DCD5 / ICD7 / ImCD9 recentes |
| GET | `/ric/v1/cmf/tables/<tabela>` | | visão FetchAll (DCD4, ICD3, ICD6, ImCD8) |
| POST | `/ric/v1/conflictmgr/e2guidance` | requisição de E2 guidance da Fase 1 | resposta da Fase 1 |

Mensagem de controle (todos os valores são strings, como nos templates; `controlTimespan` em ms;
exatamente um entre `targetCell` / `targetUE` / `targetBearer`; `command`, `timestamp` e
`controlTimespan` são opcionais e assumem `Modify`, o instante de recepção e
`defaultControlTimespanMs`):
```json
{"source": "MRO", "command": "Modify", "targetParameter": "HOHysteresis", "targetValue": "1.5",
 "targetCell": "20", "timestamp": "Thu Dec 03 23:45:46.667 2026", "controlTimespan": "500"}
```
Veredito:
```json
{"allowed": false, "recordId": "...",
 "reason": "ICD indirect conflict with MRO's 'HOHysteresis'=1.5 on Cell:20 (prioritized: MRO)",
 "conflicts": [{"source": "ICD", "command": "Notify", "conflictType": "indirect", "groupName": "CellAffectHandoverBoundary", "decisions": [...]}]}
```
Os valores legados de `parameterId` são os do cenário NORI: 1 = `HOMeasurementOffset` (CIO),
2 = `HOHysteresis`, 3 = `HOTimeToTrigger`. Requisições malformadas recebem HTTP 400; os corpos são
limitados a 64 KiB.

O artigo encaminha toda mensagem de controle da RAN pelo componente CM. Com a Message Infrastructure
atual da Near-RT RIC isso é feito de forma cooperativa: o xApp submete cada decisão a
`/ric/v1/cmf/control` (ou `/evaluate`) e só envia o E2 RIC Control Request quando o veredito é
`allowed`.

## Arquivos CSV de resultados
O CM grava os arquivos de resultados da avaliação do artigo exatamente no layout do diretório
`simulation_results` do repositório suplementar (pacote `csvresults`):
```
results/<cenário>/<tipo>_<Wed_Aug_3_16-34-11_2022>_<usuáriosPorBS>_<tag>.csv
```
| Cenário / tag | Modo do CR |
|---------------|------------|
| `no_CM` / `MROMLB` | `disabled` ou `none` (sem resolução de conflitos) |
| `prio_MRO` / `prioMRO` | `priority`, MRO primeiro |
| `prio_MLB` / `prioMLB` | `priority`, MLB primeiro |

| Arquivo | Colunas | Origem |
|---------|---------|--------|
| `avail` | `time,availability` | disponibilidade média das BSs (média do numpy dos valores bs) |
| `lb` | `time,lb ratio` | índice de justiça de Jain das cargas das BSs (1 - disponibilidade) |
| `satis` | `time,satisfaction` | satisfação média dos usuários informada pela RAN (`nan`: nenhum usuário) |
| `bs-<id>` | `time,current bs,availability,cio,hyst,ttt` | disponibilidade informada pela RAN; cio / hyst / ttt = última decisão de `HOMeasurementOffset` / `HOHysteresis` / `HOTimeToTrigger` **permitida pelo CM** |
| `ho` | `time,previous bs,current bs,user,conn_sinr,x pos,y pos` | eventos de handover da RAN |
| `pp` | `time,current bs,user,conn_sinr,x pos,y pos,ho pp time` | deduzido pelo CM: handover de volta à BS anterior em até `pingPongPeriodMs` (10 s) |
| `rlf` | `time,current bs,user,conn_sinr,x pos,y pos` | eventos de RLF da RAN |
| `cb` | `time,user,x pos,y pos` | eventos de bloqueio de chamada da RAN |

Formato igual ao da referência: números reais como o `repr` do Python (`1.0`, `0.08`, `nan`),
fim de linha `\r\n`, carimbo de tempo do arquivo no formato de `time.ctime()`. O CM não enxerga os
usuários, então a RAN (cenário ns-3 ou um coletor de KPIs) informa o que só ela sabe:
```
POST /ric/v1/cmf/results/events   [{"type":"handover","time":17.14,"user":235,"previousBs":6,"currentBs":9,"connSinr":-22.3,"x":2729.2,"y":369.5},
                                   {"type":"rlf","time":18.24,"user":351,"currentBs":11,"connSinr":-17.4,"x":-924.7,"y":-1068.6},
                                   {"type":"callBlockade","time":19.24,"user":258,"x":2672.4,"y":126.9}]
POST /ric/v1/cmf/results/samples  {"time":150.0,"cells":[{"id":1,"availability":0.16}, ...],"satisfaction":0.95}
# enviados pelo cenário ns-3 nori-cmf.cc com --cmUrl=http://<CM>:8080
GET  /ric/v1/cmf/results          execução corrente (diretório, arquivos, linhas)
POST /ric/v1/cmf/results/restart  fecha os arquivos e inicia uma nova execução (tempo volta a 0)
```
`time` é o tempo de simulação em s; se omitido, o CM usa o tempo desde o início da execução.
Com `sampling: timer` (padrão) o CM faz uma leitura a cada `sampleIntervalMs`, como o simulador de
referência (linhas `0.0`, `1.0`, `2.0`, ... com os últimos valores informados, `nan` antes do
primeiro relatório); com `sampling: report` ele grava uma linha por requisição `/samples`, com o
`time` dela.

Verificação (`csvresults/results_test.go`): reproduzir as entradas contidas nos 78 arquivos de
referência (eventos, disponibilidade por BS, satisfação, decisões de cio/hyst/ttt) gera todos eles
byte a byte, exceto 2 dos 3003 valores de `lb` (no_CM t=668 s, prio_MLB t=519 s), que o simulador
de referência arredondou de outra forma (2 ulp). Os primeiros 60 s de `no_CM` fazem parte dos testes
unitários; para a verificação completa, defina `CMF_REFERENCE_RESULTS=<clone>/simulation_results`.

## Configuração
Seção `controls` do arquivo de configuração do xapp-frame, ver `config/config-file.json`:
`stateDuration`, `db.backend` (`sdl` | `memory`), `db.namespace`, e `cmf.*` (`mode`,
`priority`, `defaultControlTimespanMs`, `maxClockSkewMs`, `implicitPenaltyMs`, `historySize`,
`imcd.*`, `pmon.*`, `parameterGroups`), e `results.*` (`enabled`, `directory`, `scenario`, `tag`,
`xapps`, `usersPerBS`, `cells`, `sampling`, `sampleIntervalMs`, `pingPongPeriodMs`,
`initial.{cio,hyst,ttt}`). Valores não definidos mantêm os padrões de `cmf.DefaultConfig()` e
`csvresults.DefaultConfig()` (19 células `1`..`19`, 20 usuários por BS, cio 0.0 / hyst 1.0 / ttt 0.08
iniciais, como nos arquivos de referência).
`parameterGroups` popula a tabela `ParameterGroups` apenas quando ela está vazia; depois disso, use
`PUT /ric/v1/cmf/parametergroups`. Alterações no arquivo exigem reinício.

O xapp-frame lê os números de porta como números JSON (floats) e escolhe o parser pela extensão do
arquivo: num arquivo `.yaml`, escreva as portas como `8080.0` / `4560.0`.

## Implantação na Near-RT RIC
O CM é um componente da plataforma Near-RT RIC (Fig. 2 do artigo), por isso é instalado no
namespace `ricplt`, como os componentes do ric-dep (e2mgr, submgr, ...), a partir do chart Helm
`helm/conflictmgr` (release `r4-conflictmgr`):
```
deploy/deploy.sh                                   # compila (roda os testes), envia a imagem, instala
deploy/deploy.sh --skip-build --mode disabled      # cenário no_CM
deploy/deploy.sh --skip-build --mode priority --priority MRO,MLB   # prio_MRO (MLB,MRO: prio_MLB)
```
- Objetos do Kubernetes: `deployment-ricplt-conflictmgr`, `service-ricplt-conflictmgr-http` (8080) e
  `service-ricplt-conflictmgr-rmr` (4560/4561), configmaps `configmap-ricplt-conflictmgr-appconfig`
  (`config-file.json`, `router.txt`) e `configmap-ricplt-conflictmgr-env`; as configurações do SDL
  vêm de `configmap-ricplt-dbaas-appconfig`, como nos demais componentes da plataforma.
- `conflictmgr.controls` em `helm/conflictmgr/values.yaml` é a seção `controls` acima; `--mode` /
  `--priority` sobrescrevem `controls.cmf` com `helm --set`, de modo que um único chart atende a
  todos os cenários. A configuração é montada em `/opt/ric/config/config-file.json` (`CFG_FILE`);
  uma alteração reinicia o pod.
- Os xApps (namespace `ricxapp`) acessam o CM por REST em
  `http://service-ricplt-conflictmgr-http.ricplt:8080` (o `CMF_EVALUATE_URL` padrão do xApp-MRO
  e do xApp-MLB). O CM não envia nem recebe mensagens RMR (tabela de rotas estática vazia) e não se
  registra no appmgr, que só acompanha xApps.
- Os resultados CSV vão para o diretório do nó `/var/lib/conflictmgr/results/<cenário>/` (hostPath
  montado no mesmo caminho, `conflictmgr.resultsHostPath`), com `sampling: report` (a RAN carimba
  cada amostra com o tempo de simulação). Os arquivos pertencem ao root.
- Para remover: `helm uninstall r4-conflictmgr -n ricplt`.

O experimento completo do artigo (CM, xApps, ns-3, resultados) é executado pelo `run_experiment.sh`
do diretório pai.

## Estrutura de pastas do projeto
- `/main`: ponto de entrada (xapp-frame, SDL, rotas REST)
- `/cmf`: o framework (CD Agent, PMon, CR Agent, mensagens, interface do banco de dados), apenas biblioteca padrão
- `/csvresults`: arquivos CSV de resultados no layout do repositório de referência
- `/helm/conflictmgr`: chart Helm do componente de plataforma (namespace ricplt)
- `/deploy`: script de implantação (build, push, helm upgrade --install)
- `/sdlstore`: tabelas do CMF no SDL (um namespace por tabela: `<db.namespace>.<tabela>`)
- `/procedures`: handlers REST, E2 guidance da Fase 1
- `/config`: leitura de `controls` e configuração de exemplo
- `/constants`: constantes e rotas
- `/docs`: documentação de referência gerada (`docs/api/`) e o seu gerador (`docs/tools/godocgen`)

## Compilação e testes
```
go test ./cmf/ ./csvresults/ ./sdlstore/ ./procedures/ ./config/   # não precisa de RMR
go build ./main                                        # precisa dos headers/biblioteca RMR (cgo)
docker build -t conflictmgr .                          # roda todos os testes (Go 1.19) e compila
```

## Documentação de referência
A documentação de cada pacote Go, gerada a partir dos comentários do código, fica em `docs/api/`:
abra `docs/api/index.html` no navegador ou leia `docs/api/index.md` direto no GitHub. Depois de
alterar o código, regenere com
```
docs/generate_docs.sh        # usa o Go local (>= 1.19) ou, sem ele, a imagem Docker golang:1.19
```
O gerador (`docs/tools/godocgen`) só lê o código-fonte com `go/doc`: não compila nada e não precisa
do RMR. Ele é um módulo Go separado, por isso não entra no `go test ./...` nem na imagem do CM. O
repositório O-RAN_CMF_NORI usa o mesmo gerador para incluir estes pacotes no seu site de
documentação.

## Notas de projeto
- O ponto de entrada gRPC da Fase 1 (`pkg/grpc` do xapp-frame) não existe em nenhuma versão
  publicada do xapp-frame (v0.9.16 .. v0.9.22, master), então o módulo da Fase 1 não podia ser
  compilado. A sua requisição de E2 guidance é atendida por REST pelo CMF (`procedures/e2guidance.go`);
  o tipo de recurso SLICE não é um alvo de controle do CMF (usuários, células, bearers) e é recusado.
- A detecção é serializada por um mutex: rode uma única réplica.
- Timestamps de mensagem mais distantes que `maxClockSkewMs` do relógio do CM são substituídos pelo
  instante de recepção, para que um relógio errado num xApp não mantenha uma decisão em vigor para
  sempre.
- O PMon é estatístico (linha de base EWMA por nó e KPI, limiar relativo; amostras degradadas não
  atualizam a linha de base). O artigo também admite detecção baseada em IA/ML.
- O ImCD restringe os dados de PM ao seu nó: uma decisão é correlacionada com dados de PM do nó N
  quando o id do seu alvo é N ou começa com N seguido de `-`, `:`, `.`, `/` ou `_` ("000-000-000"
  contém "000-000-000-000001"; no NORI o nó "1" é a célula "1" e não contém a célula "12").
- A entrada de dados de PM é o template ImCD1 (JSON no estilo VES perfStream). Indicações E2SM-KPM
  não são decodificadas aqui; um componente inscrito no KPM precisa encaminhá-las nesse formato.
- Os arquivos CSV são gravados sob o diretório de trabalho (`/conflict/results` na imagem, um
  `VOLUME`): monte um volume persistente para mantê-los. As linhas são descarregadas no disco após
  cada requisição e leitura; os ids são restritos a `[A-Za-z0-9_-]` (sem injeção de fórmula CSV ou
  de caminho).
- A interface REST não tem autenticação, como os demais endpoints REST da Near-RT RIC: restrinja-a ao
  namespace dos xApps com uma NetworkPolicy do Kubernetes.
