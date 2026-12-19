package suite

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/burst"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/experiment/spec"
	"github.com/moeryomenko/k8labs/internal/experiment/synthetic"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
	"github.com/moeryomenko/k8labs/internal/release"
)

func TestMain(m *testing.M) {
	showVersion := flag.Bool("version", false, "print release manifest")

	flag.Parse()

	if *showVersion {
		b, err := release.JSON()
		if err != nil {
			os.Exit(1)
		}

		_, err = os.Stdout.Write(b)
		if err != nil {
			os.Exit(1)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

func TestExperiments(t *testing.T) {
	if os.Getenv("K8LABS_SIM_DESCRIPTOR") == "" {
		t.Skip("compiled simulation requires a descriptor")
	}

	RegisterFailHandler(Fail)
	RunSpecs(t, "Experiments")
}

var _ = Describe("offline simulation", func() {
	It(
		"synthetic factorial analysis",
		Label("synthetic-factorial"),
		Serial,
		SpecTimeout(30*time.Second),
		func(ctx SpecContext) {
			lease := os.NewFile(3, "simulation-lease")
			Expect(lease).NotTo(BeNil())
			_, err := lease.Stat()
			Expect(err).NotTo(HaveOccurred())
			Expect(syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)).To(Succeed())

			descriptorPath := os.Getenv("K8LABS_SIM_DESCRIPTOR")
			descriptor := mustRead(descriptorPath)

			var d synthetic.Descriptor
			Expect(json.Unmarshal(descriptor, &d)).To(Succeed())
			Expect(d.Format).To(Equal("k8labs.synthetic-factorial-descriptor/v1"))
			Expect(release.Verify(d.Release)).To(Succeed())
			Expect(filepath.Clean(d.Directory)).To(Equal(filepath.Dir(descriptorPath)))
			Expect(filepath.Clean(d.Fixture)).To(Equal(filepath.Join(d.Directory, "fixture.json")))
			AddReportEntry("descriptor", evidence.Hash(descriptor))

			fixture := mustRead(d.Fixture)
			Expect(evidence.Hash(fixture)).To(Equal(d.FixtureHash))
			Expect(evidence.WriteNewBytes(filepath.Join(d.Directory, "analysis.started"), descriptor)).To(Succeed())
			result, err := synthetic.Analyze(fixture, d.FixtureHash)
			Expect(err).NotTo(HaveOccurred())
			raw, err := json.Marshal(result)
			Expect(err).NotTo(HaveOccurred())
			Expect(evidence.WriteNewBytes(filepath.Join(d.Directory, "analysis.json"), append(raw, 10))).To(Succeed())
		},
	)
	It("simulated block b001", Label("block-b001"), Serial, SpecTimeout(130*time.Second), func(ctx SpecContext) {
		lease := os.NewFile(3, "simulation-lease")
		Expect(lease).NotTo(BeNil())
		_, leaseErr := lease.Stat()
		Expect(leaseErr).NotTo(HaveOccurred())
		Expect(syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)).To(Succeed())

		d, err := evidence.ReadDescriptor(os.Getenv("K8LABS_SIM_DESCRIPTOR"))
		Expect(err).NotTo(HaveOccurred())
		fixture, err := os.ReadFile(d.Fixture)
		Expect(err).NotTo(HaveOccurred())
		Expect(evidence.Hash(fixture)).To(Equal(d.FixtureHash))
		AddReportEntry("descriptor", evidence.Hash(mustRead(os.Getenv("K8LABS_SIM_DESCRIPTOR"))))

		sim, err := placement.PrepareSimulation(fixture)
		Expect(err).NotTo(HaveOccurred())

		workerNames := sim.Workers
		frozen := binding.Simulated(d.DesignHash, d.FixtureHash, workerNames)
		canonical, bindingHash, err := binding.Freeze(frozen)
		Expect(err).NotTo(HaveOccurred())
		persisted, err := os.ReadFile(filepath.Join(d.Directory, "binding.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted).To(Equal(canonical))

		state := baselineLabel
		treatment := ""
		driver := reconcile.Driver{
			Lock: func(context.Context) (func(), error) { return func() {}, nil },
			Observe: func(_ context.Context, goal reconcile.Goal) (reconcile.Observation, error) {
				wanted := baselineLabel
				if goal == reconcile.FixturePrepare {
					wanted = treatment
				}

				if state == wanted {
					return reconcile.Observation{Done: true}, nil
				}

				return reconcile.Observation{Selected: wanted}, nil
			},
			Actions: []reconcile.Action{
				{ID: baselineLabel, Run: func(context.Context, *reconcile.LabOperation) (reconcile.Result, error) {
					state = baselineLabel
					return reconcile.Result{}, nil
				}},
				{ID: policyLeastAllocated, Run: func(context.Context, *reconcile.LabOperation) (reconcile.Result, error) {
					state = policyLeastAllocated
					return reconcile.Result{}, nil
				}},
				{ID: policyMostAllocated, Run: func(context.Context, *reconcile.LabOperation) (reconcile.Result, error) {
					state = policyMostAllocated
					return reconcile.Result{}, nil
				}},
			},
		}

		DeferCleanup(func(cleanup SpecContext) {
			bounded, cancel := context.WithTimeout(cleanup, 4*time.Second)
			defer cancel()

			Expect(driver.Run(bounded, reconcile.FixtureRestore, d.DesignHash)).To(Succeed())
			Expect(state).To(Equal(baselineLabel))
		}, NodeTimeout(5*time.Second))

		bounded, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()

		for _, cell := range d.Cells {
			treatment = cell.Profile
			start, err := evidence.StartDescriptor(d, cell)
			Expect(err).NotTo(HaveOccurred())

			adapter := &simulatedAdapter{
				binding:    frozen,
				driver:     &driver,
				state:      &state,
				profile:    cell.Profile,
				designHash: d.DesignHash,
				cellID:     cell.ID,
				simulation: sim,
			}
			current := attempt.Attempt{
				Format:        "k8labs.attempt/v1",
				RunID:         d.Run,
				BlockID:       d.Block,
				AttemptID:     fmt.Sprint(d.Attempt),
				DesignDigest:  d.DesignHash,
				BindingDigest: bindingHash,
				State:         "started",
			}
			result, err := burst.Run(
				bounded,
				burst.Input{
					Lease:            lease,
					CellID:           cell.ID,
					MarkerDescriptor: start,
					Journal:          ownership.Store{Path: filepath.Join(d.Directory, "fixture-journal.json")},
					AttemptDir:       d.Directory,
					Attempt:          current,
					PlannedCells:     []string{"p01", "p02"},
					Binding:          frozen,
					Profile:          cell.Profile,
					Workers:          workerNames,
				},
				adapter,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(spec.HavePlacementEvidence())
			Expect(state).To(Equal(baselineLabel))

			raw, err := json.Marshal(result)
			Expect(err).NotTo(HaveOccurred())

			m := evidence.Manifest{
				Version:         "k8labs.simulated-cell/v1",
				Run:             d.Run,
				Block:           d.Block,
				Attempt:         d.Attempt,
				Cell:            cell,
				DesignHash:      d.DesignHash,
				FixtureHash:     d.FixtureHash,
				ResultHash:      evidence.Hash(raw),
				Simulated:       true,
				CleanupVerified: true,
				Result:          raw,
			}
			Expect(evidence.WriteJSON(filepath.Join(d.Directory, cell.ID+".json"), m)).To(Succeed())
		}
	})
})

func mustRead(path string) []byte {
	b, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())

	return b
}
