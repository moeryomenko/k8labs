# Placement test topology

This overlay previews a control plane and three workers using the stock worker
class. It replaces the existing worker deployment list and would remove the
custom-worker deployment if applied to that cluster. Use it only with an
explicitly assigned isolated lab after verifying ownership and capacity. The
experiment CLI does not apply it.

Render offline with `kubectl kustomize research/kube-sched/overlays/three-workers`.
The rendered topology alone does not establish worker readiness, homogeneous
kernels, available slots, scheduler profile, or cleanup eligibility.
