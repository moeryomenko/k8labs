// Package cpuhistorical represents offline Phase 4–6 research inputs.
package cpuhistorical

import (
	"fmt"
	"strings"
)

type Workload struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	Request         string `json:"cpu_request"`
	Limit           string `json:"cpu_limit"`
	Workers         int    `json:"workers,omitempty"`
	DurationSeconds int    `json:"duration_seconds"`
	Image           string `json:"image"`
}
type Plan struct {
	Format    string     `json:"format"`
	Scope     string     `json:"scope"`
	Workloads []Workload `json:"workloads"`
}

const NginxConfig = `events { worker_connections 1024; }
http {
  access_log off;
  error_log /dev/null;
  server {
    listen 80;
    location / { return 200 "OK\n"; add_header Content-Type text/plain; }
    location /health { return 200 "healthy\n"; add_header Content-Type text/plain; }
  }
}
`

const WRKScript = `done = function(summary, latency, requests)
  io.write("---WRK_RESULTS_START---\n")
  io.write(string.format("duration_s,%f\n", summary.duration / 1000000))
  io.write(string.format("requests,%d\n", summary.requests))
  io.write(string.format("bytes,%d\n", summary.bytes))
  for _, key in ipairs({"connect", "read", "write", "timeout"}) do
    io.write(string.format("errors_%s,%d\n", key, summary.errors[key]))
  end
  for _, key in ipairs({"min", "max", "mean", "stdev"}) do
    io.write(string.format("latency_%s_us,%f\n", key, latency[key]))
  end
  for _, item in ipairs({{50,"p50"}, {75,"p75"}, {90,"p90"}, {95,"p95"}, {99,"p99"}, {99.9,"p999"}}) do
    io.write(string.format("latency_%s_us,%f\n", item[2], latency:percentile(item[1])))
  end
  io.write("---WRK_RESULTS_END---\n")
end
`

// PlanWorkloads preserves historical input configurations. Mutable image tags
// identify old inputs only; this preview does not authorize an execution.
func PlanWorkloads(kind string) (Plan, error) {
	var workloads []Workload

	switch kind {
	case "phase4":
		for _, v := range []struct{ name, request, limit string }{{valueHeavy, tenthCPU, halfCPU}, {"moderate", halfCPU, "1500m"}, {valueLight, oneCPU, value3000m}, {"no", value2000m, value4000m}} {
			workloads = append(
				workloads,
				Workload{
					Name:            "cpu-bound-" + v.name + "-throttle",
					Kind:            "stress-ng-ackermann",
					Request:         v.request,
					Limit:           v.limit,
					Workers:         4,
					DurationSeconds: 120,
					Image:           "polinux/stress-ng:latest",
				},
			)
		}
	case workloadPhase5Nginx, "phase5-stress":
		for _, v := range []struct{ name, request, limit string }{{"no", value2000m, value4000m}, {valueLight, oneCPU, value3000m}, {valueHeavy, tenthCPU, halfCPU}} {
			if kind == workloadPhase5Nginx {
				workloads = append(
					workloads,
					Workload{
						Name:            "nginx-" + v.name + "-throttle",
						Kind:            "nginx-wrk",
						Request:         v.request,
						Limit:           v.limit,
						DurationSeconds: 120,
						Image:           "nginx:alpine",
					},
				)
			} else {
				workloads = append(workloads, Workload{Name: "latency-" + v.name + "-throttle", Kind: "stress-ng-ackermann", Request: v.request, Limit: v.limit, Workers: 2, DurationSeconds: 60, Image: "polinux/stress-ng"})
			}
		}
	case "phase6-nginx":
		for _, v := range []struct{ name, request, limit string }{{"baseline", value2000m, value4000m}, {valueLight, oneCPU, value3000m}, {"moderate", halfCPU, value2000m}, {valueHeavy, tenthCPU, halfCPU}} {
			workloads = append(
				workloads,
				Workload{
					Name:            "nginx-" + v.name,
					Kind:            "nginx-wrk",
					Request:         v.request,
					Limit:           v.limit,
					DurationSeconds: 60,
					Image:           "nginx:1.25-alpine",
				},
			)
		}
	default:
		return Plan{}, fmt.Errorf("unknown historical workload set %q", kind)
	}

	return Plan{
		Format:    "k8labs.cpu-historical-plan/v1",
		Scope:     "offline preview; image tags and execution are not qualified",
		Workloads: workloads,
	}, nil
}

// RenderManifest renders only known historical configurations. Mutable image
// tags in the result are descriptive and require independent qualification.
func RenderManifest(kind, name string) (string, error) {
	p, err := PlanWorkloads(kind)
	if err != nil {
		return "", err
	}

	var w *Workload

	for i := range p.Workloads {
		if p.Workloads[i].Name == name {
			w = &p.Workloads[i]
			break
		}
	}

	if w == nil {
		return "", fmt.Errorf("unknown workload %q", name)
	}

	if kind == "phase6-nginx" {
		return fmt.Sprintf(
			"apiVersion: v1\nkind: Pod\nmetadata:\n  name: %s\n  labels:\n    app: nginx\n    config: %s\nspec:\n  containers:\n  - name: nginx\n    image: %s\n    ports:\n    - containerPort: 80\n    resources:\n      requests:\n        cpu: %q\n        memory: 256Mi\n      limits:\n        cpu: %q\n        memory: 512Mi\n",
			w.Name,
			strings.TrimPrefix(w.Name, "nginx-"),
			w.Image,
			w.Request,
			w.Limit,
		), nil
	}

	if kind == workloadPhase5Nginx {
		return fmt.Sprintf(
			"apiVersion: v1\nkind: Pod\nmetadata:\n  name: %s\n  labels:\n    app: nginx-latency-test\n    test-type: %s\nspec:\n  containers:\n  - name: nginx\n    image: %s\n    ports:\n    - containerPort: 80\n    resources:\n      requests:\n        cpu: %q\n      limits:\n        cpu: %q\n    volumeMounts:\n    - name: nginx-config\n      mountPath: /etc/nginx/nginx.conf\n      subPath: nginx.conf\n  volumes:\n  - name: nginx-config\n    configMap:\n      name: nginx-latency-config\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: %s-svc\nspec:\n  selector:\n    test-type: %s\n  ports:\n  - port: 80\n    targetPort: 80\n  type: ClusterIP\n",
			w.Name,
			w.Name,
			w.Image,
			w.Request,
			w.Limit,
			w.Name,
			w.Name,
		), nil
	}

	if kind == "phase4" {
		return fmt.Sprintf(
			"apiVersion: v1\nkind: Pod\nmetadata:\n  name: %s\n  labels:\n    workload-type: cpu-bound\n    qos-class: burstable\n    experiment: phase4-throttling\nspec:\n  restartPolicy: Never\n  containers:\n  - name: workload\n    image: %s\n    command: [\"stress-ng\"]\n    args: [\"--cpu\", %q, \"--cpu-method\", \"ackermann\", \"--timeout\", %q, \"--metrics-brief\", \"--verbose\"]\n    resources:\n      requests:\n        cpu: %q\n        memory: 128Mi\n      limits:\n        cpu: %q\n        memory: 256Mi\n",
			w.Name,
			w.Image,
			fmt.Sprint(w.Workers),
			fmt.Sprintf("%ds", w.DurationSeconds),
			w.Request,
			w.Limit,
		), nil
	}

	return fmt.Sprintf(
		"apiVersion: v1\nkind: Pod\nmetadata:\n  name: %s\n  labels:\n    test-type: latency-test\n    config: %s\nspec:\n  restartPolicy: Never\n  containers:\n  - name: stress\n    image: %s\n    args: [\"--cpu\", %q, \"--cpu-method\", \"ackermann\", \"--timeout\", %q, \"--metrics-brief\"]\n    resources:\n      requests:\n        cpu: %q\n      limits:\n        cpu: %q\n",
		w.Name,
		w.Name,
		w.Image,
		fmt.Sprint(w.Workers),
		fmt.Sprintf("%ds", w.DurationSeconds),
		w.Request,
		w.Limit,
	), nil
}
