#!/usr/bin/env bats
setup() {
  root=$(cd "$BATS_TEST_DIRNAME/../../.." && pwd -P)
  runner="$root/research/sched-core-modes/experiments/run-matrix.sh"
}
@test "offline simulation emits synthetic rows" {
  run "$runner" --simulate --profile pilot --scenarios quota --modes smp
  [ "$status" -eq 0 ]
  [[ "$output" == *'"scope":"synthetic"'* ]]
  [[ "$output" == *'"campaign_eligible":false'* ]]
}
@test "live dispatch is unqualified" {
  run "$runner" --profile pilot
  [ "$status" -ne 0 ]
  [[ "$output" == *unqualified* ]]
}
@test "invalid or duplicate modes are rejected" {
  run "$runner" --plan --profile pilot --modes smp,smp
  [ "$status" -ne 0 ]
}
