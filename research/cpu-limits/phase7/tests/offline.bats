#!/usr/bin/env bats
setup() {
  root=$(cd "${BATS_TEST_DIRNAME}/../../../.." && pwd -P)
  runner="${root}/research/cpu-limits/phase7/run-all-phase7.sh"
}
@test "no implicit live campaign" {
  run "${runner}"
  [ "${status}" -ne 0 ]
  [[ "${output}" == *"unqualified"* ]]
}
@test "cgroup help works outside the repository" {
  cd "${BATS_TEST_TMPDIR}"
  run "${runner}" cgroup --help
  [ "${status}" -eq 0 ]
  [[ "${output}" == *"--root"* ]]
  [[ "${output}" == *"--group"* ]]
}
@test "kernel help works outside the repository" {
  cd "${BATS_TEST_TMPDIR}"
  run "${runner}" kernel --help
  [ "${status}" -eq 0 ]
  [[ "${output}" == *"--input"* ]]
}
