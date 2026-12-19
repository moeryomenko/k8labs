package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// ApplyRequest applies only an existing, exactly identified resource. The
// owner probe must verify installation, cluster and resource ownership from
// fresh inventory. Satisfied must verify the live postcondition.
type ApplyRequest struct {
	Key, FieldManager string
	Desired           client.Object
	TargetUID         types.UID
	TargetGeneration  int64
	Owner             ownership.Identity
	Journal           ownership.Store
	VerifyOwner       func(context.Context, client.Object) (ownership.Identity, error)
	Satisfied         func(client.Object) bool
	ValidateDesired   func(client.Object, client.Object) error
	// JournalProjection returns a reviewed non-sensitive before-image or observation.
	JournalProjection func(client.Object) (json.RawMessage, error)
}
type applyPreconditions struct {
	UID           types.UID `json:"uid"`
	Generation    int64     `json:"generation"`
	DesiredSHA256 string    `json:"desired_sha256"`
	FieldManager  string    `json:"field_manager"`
}

func (m Management) ApplyExisting(ctx context.Context, r ApplyRequest) error {
	return applyExisting(ctx, m.Client, m.Reader, m.Identity, r)
}

func (w Workload) ApplyExisting(ctx context.Context, r ApplyRequest) error {
	return applyExisting(ctx, w.Client, w.Reader, w.Identity, r)
}

// applyExisting must run under the applicable lease. It never forces field
// ownership and never creates missing resources.
func applyExisting(ctx context.Context, c client.Client, reader client.Reader, cluster Identity, r ApplyRequest) error {
	if err := validateApplyRequest(&r); err != nil {
		return err
	}

	if invalidApplyRequest(c, reader, &r) || r.JournalProjection == nil {
		return errors.New("incomplete apply request")
	}

	if err := r.Owner.Validate(); err != nil {
		return err
	}

	if err := verify(ctx, reader, cluster); err != nil {
		return err
	}

	desiredJSON, err := json.Marshal(r.Desired)
	if err != nil {
		return err
	}

	hash := sha256.Sum256(desiredJSON)

	pre, err := json.Marshal(
		applyPreconditions{r.TargetUID, r.TargetGeneration, hex.EncodeToString(hash[:]), r.FieldManager},
	)
	if err != nil {
		return err
	}

	fetch := func(ctx context.Context) (client.Object, ownership.Identity, error) {
		if err := verify(ctx, reader, cluster); err != nil {
			return nil, ownership.Identity{}, err
		}

		return fetchObservedObject(reader, &r, ctx)
	}

	before, beforeErr := prepareApplyIntent(ctx, &r, fetch)
	if beforeErr != nil {
		return beforeErr
	}

	effect := reconcile.OwnedEffect{
		Journal: r.Journal,
		Record:  ownership.Record{Key: r.Key, Action: "kube/apply", Owner: r.Owner, Before: before, Preconditions: pre},
		Inspect: func(ctx context.Context) (ownership.Identity, bool, json.RawMessage, error) {
			return inspectAppliedObject(&r, fetch, ctx)
		},
		Apply: func(ctx context.Context, _ string) (json.RawMessage, error) {
			return applyDesiredObject(c, &r, fetch, ctx)
		},
	}

	return stepExistingEffect(ctx, effect)
}

func stepExistingEffect(ctx context.Context, effect reconcile.OwnedEffect) error {
	for range 2 {
		done, e := effect.Step(ctx)
		if e != nil {
			return e
		}

		if done {
			return nil
		}
	}

	return errors.New("apply postcondition not observed")
}

func invalidApplyRequest(c client.Client, reader client.Reader, r *ApplyRequest) bool {
	return c == nil || reader == nil || r.Key == "" || r.FieldManager == "" || r.Desired.GetName() == "" ||
		r.TargetUID == "" ||
		r.TargetGeneration < 0 ||
		r.VerifyOwner == nil ||
		r.Satisfied == nil ||
		r.ValidateDesired == nil
}

func prepareApplyIntent(
	ctx context.Context,
	r *ApplyRequest,
	fetch func(ctx context.Context) (client.Object, ownership.Identity, error),
) (json.RawMessage, error) {
	current, _, err := fetch(ctx)
	if err != nil {
		return nil, err
	}

	if err := r.ValidateDesired(current, r.Desired); err != nil {
		return nil, err
	}

	before, err := r.JournalProjection(current)
	if err == nil && !json.Valid(before) {
		err = errors.New("invalid journal projection")
	}

	if err != nil {
		return nil, err
	}

	records, dirty, err := r.Journal.Read()
	if err != nil {
		return nil, err
	}

	if dirty {
		return nil, errors.New("journal is dirty")
	}

	for i := range records {
		record := &records[i]
		if record.Key == r.Key {
			before = record.Before
			break
		}
	}

	return before, nil
}

func applyDesiredObject(
	c client.Client,
	r *ApplyRequest,
	fetch func(ctx context.Context) (client.Object, ownership.Identity, error),
	ctx context.Context,
) (json.RawMessage, error) {
	obj, _, e := fetch(ctx)
	if e != nil {
		return nil, e
	}

	if obj.GetGeneration() != r.TargetGeneration {
		return nil, errors.New("resource generation changed")
	}

	if e := r.ValidateDesired(obj, r.Desired); e != nil {
		return nil, e
	}

	desired, ok := r.Desired.DeepCopyObject().(client.Object)
	if !ok {
		return nil, errors.New("invalid desired object")
	}

	desired.SetUID(r.TargetUID)
	desired.SetResourceVersion(obj.GetResourceVersion())
	// The raw apply patch retains support for arbitrary reviewed object types.
	payload, e := json.Marshal(desired)
	if e != nil {
		return nil, e
	}

	if e = c.Patch(ctx, desired, client.RawPatch(types.ApplyPatchType, payload), client.FieldOwner(r.FieldManager)); e != nil {
		return nil, fmt.Errorf("server-side apply: %w", e)
	}

	return json.RawMessage(`{"applied":true}`), nil
}

func inspectAppliedObject(
	r *ApplyRequest,
	fetch func(ctx context.Context) (client.Object, ownership.Identity, error),
	ctx context.Context,
) (resultOwner ownership.Identity, complete bool, resultObservation json.RawMessage, resultErr error) {
	obj, owner, e := fetch(ctx)
	if e != nil {
		return owner, false, nil, e
	}

	done := r.Satisfied(obj)
	if !done && obj.GetGeneration() != r.TargetGeneration {
		return owner, false, nil, errors.New("resource generation changed")
	}

	if done && obj.GetGeneration() < r.TargetGeneration {
		return owner, false, nil, errors.New("stale resource generation")
	}

	data, e := r.JournalProjection(obj)
	if e == nil && !json.Valid(data) {
		e = errors.New("invalid journal projection")
	}

	return owner, done, data, e
}

func fetchObservedObject(
	reader client.Reader,
	r *ApplyRequest,
	ctx context.Context,
) (client.Object, ownership.Identity, error) {
	typ := reflect.TypeOf(r.Desired)
	if typ.Kind() != reflect.Pointer || reflect.ValueOf(r.Desired).IsNil() {
		return nil, ownership.Identity{}, errors.New("desired object must be a non-nil pointer")
	}

	obj, ok := reflect.New(typ.Elem()).Interface().(client.Object)
	if !ok {
		return nil, ownership.Identity{}, errors.New("invalid desired object")
	}

	obj.GetObjectKind().SetGroupVersionKind(r.Desired.GetObjectKind().GroupVersionKind())

	if err := reader.Get(ctx, client.ObjectKeyFromObject(r.Desired), obj); err != nil {
		return nil, ownership.Identity{}, err
	}

	if obj.GetUID() != r.TargetUID {
		return nil, ownership.Identity{}, errors.New("resource UID changed")
	}

	owner, err := r.VerifyOwner(ctx, obj)
	if err != nil {
		return nil, owner, err
	}

	if err := r.Owner.Match(owner); err != nil {
		return nil, owner, err
	}

	return obj, owner, nil
}

func validateApplyRequest(r *ApplyRequest) error {
	if r.Desired == nil || reflect.ValueOf(r.Desired).Kind() != reflect.Pointer || reflect.ValueOf(r.Desired).IsNil() {
		return errors.New("desired object must be a non-nil pointer")
	}

	if _, ok := r.Desired.(*corev1.Secret); ok {
		return errors.New("secret resources are unsupported")
	}

	gvk := r.Desired.GetObjectKind().GroupVersionKind()
	if gvk.Kind == "" || gvk.Version == "" {
		return errors.New("explicit resource kind and version required")
	}

	if gvk.Group == "" && gvk.Kind == "Secret" {
		return errors.New("secret resources are unsupported")
	}

	return nil
}
