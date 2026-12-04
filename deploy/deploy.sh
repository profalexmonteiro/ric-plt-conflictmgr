#!/bin/bash
# Builds and installs the Conflict Manager (ric-plt-conflictmgr) as a component of
# the Near-RT RIC platform, in the ricplt namespace, like the ric-dep components
# (Helm release r4-conflictmgr, chart helm/conflictmgr).
#
#   deploy/deploy.sh [--mode disabled|none|priority] [--priority MRO[,MLB]] [--skip-build]
#
# The CR mode selects the scenario of the CSV results (no_CM, prio_MRO, prio_MLB);
# the CSV files are written on the node under /var/lib/conflictmgr/results.
# The xApps reach the CM at http://service-ricplt-conflictmgr-http.ricplt:8080.
set -euo pipefail

cd "$(dirname "$0")/.."
NAME=conflictmgr
RELEASE=r4-$NAME
NAMESPACE=ricplt
REGISTRY=127.0.0.1:5001
IMAGE=$REGISTRY/$NAME:1.0.0
MODE=""
PRIORITY=""
BUILD=1

while [[ $# -gt 0 ]]; do
    case "$1" in
        --mode) MODE="$2"; shift 2 ;;
        --priority) PRIORITY="$2"; shift 2 ;;
        --skip-build) BUILD=0; shift ;;
        -h|--help) sed -n '2,11p' "$0"; exit 0 ;;
        *) echo "unknown option $1" >&2; exit 2 ;;
    esac
done
case "$MODE" in ""|disabled|none|priority) ;; *) echo "invalid mode $MODE" >&2; exit 2 ;; esac
[[ -z "$PRIORITY" || "$PRIORITY" =~ ^[A-Za-z0-9_-]+(,[A-Za-z0-9_-]+)*$ ]] || { echo "invalid priority $PRIORITY" >&2; exit 2; }

if [[ $BUILD -eq 1 ]]; then
    echo "----------------- Building $IMAGE (runs the unit tests) -----------------"
    docker build . -t "$IMAGE" --network host
    docker push "$IMAGE"
fi

SET=(--set-string "conflictmgr.deployId=$(date +%s%N)")
[[ -n "$MODE" ]] && SET+=(--set "conflictmgr.controls.cmf.mode=$MODE")
[[ -n "$PRIORITY" ]] && SET+=(--set "conflictmgr.controls.cmf.priority={$PRIORITY}")
echo "----------------- Installing $RELEASE in $NAMESPACE ${MODE:+(mode $MODE${PRIORITY:+, priority $PRIORITY})} -----------------"
# deployId changes the pod template: exactly one new pod (strategy Recreate, imagePullPolicy
# Always), which pulls the image again and starts a new CSV file set.
helm upgrade --install $RELEASE helm/$NAME -n $NAMESPACE "${SET[@]}"
if ! kubectl rollout status -n $NAMESPACE deployment/deployment-$NAMESPACE-$NAME --timeout=180s; then
    echo "INSTALLATION ERROR" >&2
    kubectl get pods -n $NAMESPACE -l app=$NAMESPACE-$NAME >&2 || true
    kubectl logs -n $NAMESPACE deployment/deployment-$NAMESPACE-$NAME --tail=20 >&2 || true
    exit 1
fi

IP=$(kubectl get svc -n $NAMESPACE service-$NAMESPACE-$NAME-http -o jsonpath='{.spec.clusterIP}')
echo "Conflict Manager: http://$IP:8080 (in the cluster: http://service-$NAMESPACE-$NAME-http.$NAMESPACE:8080)"
