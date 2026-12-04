## Conflict Manager

Table of contents
- Introduction
- Conflict Mitigation Framework (CMF)
- REST interface
- CSV result files
- Configuration
- Deployment on the Near-RT RIC
- Project folders structure
- Building and testing
- Design notes

## Introduction
This module is the Conflict Mitigation (CM) component of the Near-RT RIC. It identifies
overlapping or conflicting RAN control decisions of multiple xApps and decides which of them
take effect.

E.g., an MLB xApp moves the handover boundary of a cell (CIO) to relieve its load while an MRO
xApp, at the same time, changes the hysteresis / time-to-trigger of the same cell because of a
high handover failure rate. Without a conflict mitigation function the users at the cell edge are
"ping-ponged" between the cells.

## Conflict Mitigation Framework (CMF)
The module implements the framework of C. Adamczyk and A. Kliks, *"Conflict Mitigation Framework
and Conflict Detection in O-RAN Near-RT RIC"*, IEEE Communications Magazine, Dec. 2023
(DOI 10.1109/MCOM.018.2200752), with the message templates of its supplementary material
(https://github.com/czezy/O-RAN_CMF_CM2023, `json_messages/`).

| Paper (Fig. 2)                       | Code |
|--------------------------------------|------|
| CD Agent - Direct Conflict Detection (DCD), pre-action | `cmf/cdagent.go` `DetectDirect` |
| CD Agent - Indirect Conflict Detection (ICD), pre-action | `cmf/cdagent.go` `DetectIndirect` |
| CD Agent - Implicit Conflict Detection (ImCD), post-action | `cmf/cdagent.go` `DetectImplicit` |
| Performance Monitoring (PMon) | `cmf/pmon.go` |
| CR Agent | `cmf/cragent.go` |
| Near-RT RIC Database via SDL | `cmf/database.go` (interface, in-memory), `sdlstore/` (SDL) |
| "Recently changed parameters" | table `RecentlyChangedParameters` |
| "Parameter Group definitions" | table `ParameterGroups` |
| "Recently changed Parameter Groups" | table `RecentlyChangedParameterGroups` |
| RAN KPI degradation occurrences | table `RANKPIDegradationOccurences` (template spelling) |
| Message templates | `cmf/messages.go` |

Every step of the message flows of Figs. 3 and 4 (DCD1..DCD5, ICD1..ICD7, ImCD1..ImCD9) is
emitted to a tracer with its label. The unit tests replay the three flows with the decisions of
the reference templates and compare each emitted message with the template file
(`cmf/testdata/json_messages`, copied from the supplementary repository).

Detection logic, as defined in the paper:
- **DCD**: every control message is stored (DCD2), then compared with all currently effective
  decisions (timestamp <= now <= timestamp + controlTimespan) of other xApps; sharing the control
  target and the parameter is a direct conflict (DCD5).
- **ICD**: the target parameter is mapped onto the Parameter Groups (ICD2/ICD3); when it belongs
  to at least one, the message is noted against them (ICD4) and compared with the recent changes
  of those groups (ICD5/ICD6); an effective decision of another xApp on the same target and group,
  but on a different parameter, is an indirect conflict (ICD7). Same parameter is left to DCD.
- **ImCD**: triggered by PMon signalling a KPI degradation in PM data (ImCD1). It reuses the data
  of DCD and ICD (ImCD2..ImCD5), takes the decisions in effect at the degradation instant on
  targets of the reporting node, and keeps those on parameters / Parameter Groups modified by many
  messages (>= `minDecisions`, from >= 2 xApps). The correlation is stored (ImCD6); when the
  number of stored occurrences of the same KPI and the same xApp/parameter set reaches
  `occurrenceThreshold` (ImCD7/ImCD8) the implicit conflict is signalled (ImCD9) and those
  occurrences are removed.
  `imcd.enabled: false` turns ImCD off (PM data is accepted and ignored). The evaluation of the
  paper uses DCD and ICD only ("ImCD is not applicable in the considered scenario"), so the Helm
  chart `helm/conflictmgr` installs the CM with ImCD off; the default of the binary is on.

Conflict resolution (the paper leaves it open and evaluates prioritisation):
- `disabled`: "CMF disabled", no detection, every decision takes effect;
- `none`: conflicts detected and reported, every decision takes effect in the order provided;
- `priority`: "prioritize MRO" / "prioritize MLB" generalised to an ordered list. A decision
  conflicting with an effective decision of a strictly higher-priority xApp is blocked; the
  decisions of the prioritised xApp always take effect. A blocked decision is removed from the
  "Recently changed" tables, since it never reaches the RAN.
- implicit conflicts cannot be prevented (post-action); with `implicitPenaltyMs` > 0 the
  lower-priority xApps involved are blocked on the involved targets for that period.

## REST interface
Served on the `http` port of the xapp-frame (default 8080).

| Method | Path | Body | Answer |
|--------|------|------|--------|
| POST | `/ric/v1/cmf/control` | control message (DCD1) | verdict |
| POST | `/ric/v1/cmf/evaluate` | control message, or `{"source","cellId","parameterId","value"}` | verdict |
| POST | `/ric/v1/cmf/pmdata` | PM data (ImCD1) | `{"conflicts": [ImCD9...]}` |
| GET / PUT | `/ric/v1/cmf/parametergroups` | list of groups or ICD3 table | ICD3 table |
| GET | `/ric/v1/cmf/conflicts` | | recent DCD5 / ICD7 / ImCD9 signals |
| GET | `/ric/v1/cmf/tables/<table>` | | FetchAll view (DCD4, ICD3, ICD6, ImCD8) |
| POST | `/ric/v1/conflictmgr/e2guidance` | Phase 1 E2 guidance request | Phase 1 response |

Control message (all values are strings, as in the templates; `controlTimespan` in ms;
exactly one of `targetCell` / `targetUE` / `targetBearer`; `command`, `timestamp` and
`controlTimespan` are optional and default to `Modify`, the reception time and
`defaultControlTimespanMs`):
```json
{"source": "MRO", "command": "Modify", "targetParameter": "HOHysteresis", "targetValue": "1.5",
 "targetCell": "20", "timestamp": "Thu Dec 03 23:45:46.667 2026", "controlTimespan": "500"}
```
Verdict:
```json
{"allowed": false, "recordId": "...",
 "reason": "ICD indirect conflict with MRO's 'HOHysteresis'=1.5 on Cell:20 (prioritized: MRO)",
 "conflicts": [{"source": "ICD", "command": "Notify", "conflictType": "indirect", "groupName": "CellAffectHandoverBoundary", "decisions": [...]}]}
```
The legacy `parameterId` values are those of the NORI scenario: 1 = `HOMeasurementOffset` (CIO),
2 = `HOHysteresis`, 3 = `HOTimeToTrigger`. Malformed requests get HTTP 400; bodies are limited to
64 KiB.

The paper routes every RAN control message through the CM component. With the current Near-RT
RIC Message Infrastructure this is done cooperatively: the xApp submits each decision to
`/ric/v1/cmf/control` (or `/evaluate`) and only sends the E2 RIC Control Request when the verdict
is `allowed`.

## CSV result files
The CM writes the result files of the paper's evaluation in the exact layout of the
`simulation_results` directory of the supplementary repository (package `csvresults`):
```
results/<scenario>/<kind>_<Wed_Aug_3_16-34-11_2022>_<usersPerBS>_<tag>.csv
```
| Scenario / tag | CR mode |
|----------------|---------|
| `no_CM` / `MROMLB` | `disabled` or `none` (no conflict resolution) |
| `prio_MRO` / `prioMRO` | `priority`, MRO first |
| `prio_MLB` / `prioMLB` | `priority`, MLB first |

| File | Columns | Source |
|------|---------|--------|
| `avail` | `time,availability` | mean BS availability (numpy mean of the bs values) |
| `lb` | `time,lb ratio` | Jain's fairness index of the BS loads (1 - availability) |
| `satis` | `time,satisfaction` | mean user satisfaction reported by the RAN (`nan`: no user) |
| `bs-<id>` | `time,current bs,availability,cio,hyst,ttt` | availability reported by the RAN; cio / hyst / ttt = last `HOMeasurementOffset` / `HOHysteresis` / `HOTimeToTrigger` decision **allowed by the CM** |
| `ho` | `time,previous bs,current bs,user,conn_sinr,x pos,y pos` | handover events of the RAN |
| `pp` | `time,current bs,user,conn_sinr,x pos,y pos,ho pp time` | derived by the CM: handover back to the previous BS within `pingPongPeriodMs` (10 s) |
| `rlf` | `time,current bs,user,conn_sinr,x pos,y pos` | RLF events of the RAN |
| `cb` | `time,user,x pos,y pos` | call blockade events of the RAN |

Format as in the reference: Python `repr` floats (`1.0`, `0.08`, `nan`), `\r\n` line endings,
file timestamp of `time.ctime()`. The CM does not see the users, so the RAN (ns-3 scenario or a KPI
collector) reports what only it knows:
```
POST /ric/v1/cmf/results/events   [{"type":"handover","time":17.14,"user":235,"previousBs":6,"currentBs":9,"connSinr":-22.3,"x":2729.2,"y":369.5},
                                   {"type":"rlf","time":18.24,"user":351,"currentBs":11,"connSinr":-17.4,"x":-924.7,"y":-1068.6},
                                   {"type":"callBlockade","time":19.24,"user":258,"x":2672.4,"y":126.9}]
POST /ric/v1/cmf/results/samples  {"time":150.0,"cells":[{"id":1,"availability":0.16}, ...],"satisfaction":0.95}
# sent by the ns-3 scenario nori-cmf.cc with --cmUrl=http://<CM>:8080
GET  /ric/v1/cmf/results          current run (directory, files, rows)
POST /ric/v1/cmf/results/restart  close the files, start a new run (time back to 0)
```
`time` is the simulation time in s; omitted, the CM uses the time since the start of the run.
With `sampling: timer` (default) the CM polls every `sampleIntervalMs` like the reference simulator
(rows `0.0`, `1.0`, `2.0`, ... with the last reported values, `nan` before the first report);
with `sampling: report` it writes one row per `/samples` request, stamped with its `time`.

Verification (`csvresults/results_test.go`): replaying the inputs contained in the 78 reference
files (events, per-BS availability, satisfaction, cio/hyst/ttt decisions) reproduces all of them
byte for byte, except 2 of the 3003 `lb` values (no_CM t=668 s, prio_MLB t=519 s), which the
reference simulator rounded differently (2 ulp). The first 60 s of `no_CM` are part of the unit
tests; for the full check set `CMF_REFERENCE_RESULTS=<clone>/simulation_results`.

## Configuration
`controls` section of the xapp-frame configuration file, see `config/config-file.json`:
`stateDuration`, `db.backend` (`sdl` | `memory`), `db.namespace`, and `cmf.*` (`mode`,
`priority`, `defaultControlTimespanMs`, `maxClockSkewMs`, `implicitPenaltyMs`, `historySize`,
`imcd.*`, `pmon.*`, `parameterGroups`), and `results.*` (`enabled`, `directory`, `scenario`, `tag`,
`xapps`, `usersPerBS`, `cells`, `sampling`, `sampleIntervalMs`, `pingPongPeriodMs`,
`initial.{cio,hyst,ttt}`). Unset values keep the defaults of `cmf.DefaultConfig()` and
`csvresults.DefaultConfig()` (19 cells `1`..`19`, 20 users per BS, initial cio 0.0 / hyst 1.0 / ttt 0.08
as in the reference files).
`parameterGroups` seeds the `ParameterGroups` table only when it is empty; afterwards use
`PUT /ric/v1/cmf/parametergroups`. Changes of the file need a restart.

xapp-frame reads port numbers as JSON numbers (floats) and picks the parser from the file
extension: in a `.yaml` file write the ports as `8080.0` / `4560.0`.

## Deployment on the Near-RT RIC
The CM is a component of the Near-RT RIC platform (Fig. 2 of the paper), so it is installed in
the `ricplt` namespace like the ric-dep components (e2mgr, submgr, ...), from the Helm chart
`helm/conflictmgr` (release `r4-conflictmgr`):
```
deploy/deploy.sh                                   # build (runs the tests), push, install
deploy/deploy.sh --skip-build --mode disabled      # scenario no_CM
deploy/deploy.sh --skip-build --mode priority --priority MRO,MLB   # prio_MRO (MLB,MRO: prio_MLB)
```
- Kubernetes objects: `deployment-ricplt-conflictmgr`, `service-ricplt-conflictmgr-http` (8080) and
  `service-ricplt-conflictmgr-rmr` (4560/4561), configmaps `configmap-ricplt-conflictmgr-appconfig`
  (`config-file.json`, `router.txt`) and `configmap-ricplt-conflictmgr-env`; the SDL settings come
  from `configmap-ricplt-dbaas-appconfig`, as for the other platform components.
- `conflictmgr.controls` in `helm/conflictmgr/values.yaml` is the `controls` section above; `--mode` /
  `--priority` override `controls.cmf` with `helm --set`, so one chart serves every scenario. The
  configuration is mounted at `/opt/ric/config/config-file.json` (`CFG_FILE`); a change restarts the pod.
- The xApps (namespace `ricxapp`) reach the CM over REST at
  `http://service-ricplt-conflictmgr-http.ricplt:8080` (the default `CMF_EVALUATE_URL` of xApp-MRO
  and xApp-MLB). The CM sends and receives no RMR message (empty static route table); it does not
  register with the appmgr, which only tracks xApps.
- The CSV results go to the node directory `/var/lib/conflictmgr/results/<scenario>/` (hostPath
  mounted at the same path, `conflictmgr.resultsHostPath`), with `sampling: report` (the RAN stamps
  every sample with the simulation time). The files belong to root.
- Remove it with `helm uninstall r4-conflictmgr -n ricplt`.

The whole experiment of the paper (CM, xApps, ns-3, results) is run by `run_experiment.sh` in the
parent directory.

## Project folder structure
- `/main`: entry point (xapp-frame, SDL, REST routes)
- `/cmf`: the framework (CD Agent, PMon, CR Agent, messages, database interface), standard library only
- `/csvresults`: CSV result files in the layout of the reference repository
- `/helm/conflictmgr`: Helm chart of the platform component (namespace ricplt)
- `/deploy`: deploy script (build, push, helm upgrade --install)
- `/sdlstore`: CMF tables on SDL (one namespace per table: `<db.namespace>.<table>`)
- `/procedures`: REST handlers, Phase 1 E2 guidance
- `/config`: `controls` parsing and example configuration
- `/constants`: constants and routes

## Building and testing
```
go test ./cmf/ ./csvresults/ ./sdlstore/ ./procedures/ ./config/   # no RMR needed
go build ./main                                        # needs the RMR headers/library (cgo)
docker build -t conflictmgr .                          # runs all tests (Go 1.19), then builds
```

## Design notes
- The Phase 1 gRPC entry point (`pkg/grpc` of the xapp-frame) does not exist in any released
  xapp-frame (v0.9.16 .. v0.9.22, master), so the Phase 1 module could not be built. Its
  E2 guidance request is served over REST by the CMF (`procedures/e2guidance.go`); the SLICE
  resource type is not a CMF control target (users, cells, bearers) and is rejected.
- Detection is serialised by a mutex: run a single replica.
- Message timestamps further than `maxClockSkewMs` from the CM clock are replaced by the
  reception time, so a wrong xApp clock cannot keep a decision effective forever.
- The PMon is statistical (EWMA baseline per node and KPI, relative threshold; degraded samples
  do not update the baseline). The paper allows AI/ML-based detection as well.
- ImCD scopes PM data to its node: a decision is correlated with PM data of node N when its target
  id is N or starts with N followed by `-`, `:`, `.`, `/` or `_` ("000-000-000" owns
  "000-000-000-000001"; in NORI node "1" is cell "1" and does not own cell "12").
- The PM data input is the ImCD1 template (VES perfStream-like JSON). E2SM-KPM indications are not
  decoded here; a KPM-subscribed component has to forward them in that format.
- The CSV files are written under the working directory (`/conflict/results` in the image, a
  `VOLUME`): mount a persistent volume to keep them. Rows are flushed after every request and
  poll; ids are restricted to `[A-Za-z0-9_-]` (no CSV formula or path injection).
- The REST interface is unauthenticated, like the other Near-RT RIC REST endpoints: restrict it
  with a Kubernetes NetworkPolicy to the xApps namespace.
