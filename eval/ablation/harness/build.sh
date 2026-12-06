#!/bin/bash
# build.sh: make per-task base trees from base commit with the upstream fix reverted.
set -euo pipefail
E=/tmp/claude-0/s/647675118455/scratchpad/eval
BASE=ed4e892
declare -A FIX=([T1]=8d29f34 [T2]=207b327)
rm -rf $E/src && git clone -q /home/user/mail.app-cli $E/src
for T in T1 T2; do
  cd $E/src && git checkout -q -f $BASE && git clean -qfd
  git revert --no-commit ${FIX[$T]}
  rm -rf $E/trees/$T && mkdir -p $E/trees/$T
  git ls-files -z | xargs -0 tar -cf - | tar -xf - -C $E/trees/$T
  git revert --abort 2>/dev/null || git reset -q --hard
  # reference solution tree = base commit as is (fix present, hidden tests overlap)
done
cd $E/src && git checkout -q -f $BASE
rm -rf $E/trees/REF && mkdir -p $E/trees/REF && git ls-files -z | xargs -0 tar -cf - | tar -xf - -C $E/trees/REF
