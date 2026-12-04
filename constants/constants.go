package constants

/*
==================================================================================
Copyright (c) 2023 Capgemini .
File contains global constant variables
==================================================================================
*/

const Name = "ConflictMgr"

// STATE_DURATION is the default control timespan (ms) of Phase 1 E2 guidance
// requests (controls.stateDuration).
const STATE_DURATION = 5000

// Phase 1 resource types.
const (
	UE uint64 = iota
	CELL
	SLICE
	E2
	MISC
)

// REST routes of the CM component.
const (
	URLControl         = "/ric/v1/cmf/control"
	URLEvaluate        = "/ric/v1/cmf/evaluate"
	URLPMData          = "/ric/v1/cmf/pmdata"
	URLParameterGroups = "/ric/v1/cmf/parametergroups"
	URLConflicts       = "/ric/v1/cmf/conflicts"
	URLTables          = "/ric/v1/cmf/tables/"
	URLE2Guidance      = "/ric/v1/conflictmgr/e2guidance"

	// CSV result files (csvresults).
	URLResults        = "/ric/v1/cmf/results"
	URLResultsEvents  = "/ric/v1/cmf/results/events"
	URLResultsSamples = "/ric/v1/cmf/results/samples"
	URLResultsRestart = "/ric/v1/cmf/results/restart"
)
