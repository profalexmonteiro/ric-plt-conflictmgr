`reference/no_CM/` holds the first 60 s of the "no_CM" run of the supplementary
material of C. Adamczyk and A. Kliks, "Conflict Mitigation Framework and Conflict
Detection in O-RAN Near-RT RIC", IEEE Communications Magazine, 2023
(https://github.com/czezy/O-RAN_CMF_CM2023, `simulation_results/no_CM/`), with the
original file names, line endings and number formatting. The rows were cut at
time <= 60.0 s; nothing else was changed.

The test replays the inputs contained in those files (handover, RLF and call blockade
events, per-BS availability, user satisfaction, cio/hyst/ttt decisions) and expects the
recorder to write the same bytes. To check all 78 files of the three runs, clone the
repository and run

    CMF_REFERENCE_RESULTS=<clone>/simulation_results go test -run TestReferenceFull ./csvresults
