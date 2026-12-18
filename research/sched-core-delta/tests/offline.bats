#!/usr/bin/env bats
setup() {
  root=$(cd "$BATS_TEST_DIRNAME/../../.." && pwd -P)
  runner="$root/research/sched-core-delta/experiments/run-matrix.sh"
}
@test "synthetic selection preserves arm and block" {
  run "$runner" --simulate --profile pilot --arm custom-gov --block 02 --scenarios steal
  [ "$status" -eq 0 ]
  [[ "$output" == *'"scope":"synthetic"'* ]]
  [[ "$output" == *'"block":"02"'* ]]
}
@test "unsafe paths refuse before host helper" {
  run "$root/research/sched-core-delta/experiments/run-steal.sh"
  [ "$status" -ne 0 ]
  [[ "$output" == *unqualified* ]]
  run "$root/research/sched-core-delta/experiments/host-steal.sh" --node fake --start
  [ "$status" -ne 0 ]
  [[ "$output" == *disabled* ]]
}
@test "stock steal is rejected" {
  run "$runner" --plan --arm stock --scenarios steal
  [ "$status" -ne 0 ]
}
