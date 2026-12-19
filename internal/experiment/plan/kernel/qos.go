package kernel

// QoSJob describes one optional Kubernetes sanity-check job. Nil resources
// represent omitted Kubernetes fields, not zero CPU or memory.
type QoSJob struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Threads       int     `json:"threads"`
	RequestCPU    *string `json:"request_cpu"`
	LimitCPU      *string `json:"limit_cpu"`
	RequestMemory *string `json:"request_memory"`
	LimitMemory   *string `json:"limit_memory"`
}
type QoSBlock struct {
	ID   string   `json:"id"`
	Jobs []QoSJob `json:"jobs"`
}
type QoSPreview struct {
	Blocks          []QoSBlock        `json:"blocks"`
	Format          string            `json:"format"`
	Phase           string            `json:"phase"`
	Seed            int64             `json:"seed"`
	BlockID         string            `json:"block_id"`
	Exclusions      []string          `json:"exclusions"`
	Units           map[string]string `json:"units"`
	Claims          []string          `json:"claims"`
	Cost            CostEstimate      `json:"cost"`
	Case            string            `json:"case"`
	Executable      bool              `json:"executable"`
	Secondary       bool              `json:"secondary"`
	Image           string            `json:"image"`
	Method          string            `json:"method"`
	DurationSeconds int               `json:"duration_seconds"`
	Jobs            []QoSJob          `json:"jobs"`
	Unresolved      []string          `json:"unresolved"`
}

func QoS(seed int64) QoSPreview {
	p := QoSPreview{
		Format:     "k8labs.qos-preview/v1",
		Phase:      "preview",
		Seed:       seed,
		BlockID:    "b001",
		Exclusions: []string{"incomplete jobs", "synthetic evidence from confirmatory analysis"},
		Units: map[string]string{
			workloadCPU: "Kubernetes CPU quantity",
			"memory":    "Kubernetes memory quantity",
			"duration":  "seconds",
		},
		Case:            "sched-core-modes/kubernetes-qos",
		Claims:          []string{"lab", "workload-cluster"},
		Cost:            CostEstimate{Cells: 4},
		Secondary:       true,
		Image:           "docker.io/alexeiled/stress-ng@sha256:91f1313a67e3c8c23f3c75855019d01c4a43e2f872b099f720047f03309d8ad4",
		Method:          "matrixprod",
		DurationSeconds: 20,
		Jobs: []QoSJob{
			{
				ID:            "b001-p01",
				Name:          "qos-guaranteed",
				Threads:       2,
				RequestCPU:    new("500m"),
				LimitCPU:      new("500m"),
				RequestMemory: new("128Mi"),
				LimitMemory:   new("128Mi"),
			},
			{
				ID:            "b001-p02",
				Name:          qosBurstableLabel,
				Threads:       4,
				RequestCPU:    new("250m"),
				LimitCPU:      new("1"),
				RequestMemory: new("128Mi"),
				LimitMemory:   new("256Mi"),
			},
			{ID: "b001-p03", Name: "qos-besteffort", Threads: 2},
			{
				ID:            "b001-p04",
				Name:          "qos-quota",
				Threads:       2,
				RequestCPU:    new("250m"),
				LimitCPU:      new("500m"),
				RequestMemory: new("128Mi"),
				LimitMemory:   new("128Mi"),
			},
		},
		Unresolved: []string{"verified worker", "namespace and job ownership", "observer and cleanup binding"},
	}
	p.Blocks = []QoSBlock{{ID: p.BlockID, Jobs: append([]QoSJob(nil), p.Jobs...)}}

	return p
}
