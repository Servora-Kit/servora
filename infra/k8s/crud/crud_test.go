package crud_test

import (
	"errors"
	"testing"
	"time"

	corecrud "github.com/Servora-Kit/servora/crud"
	crudmapper "github.com/Servora-Kit/servora/crud/mapper"
	"github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	slicecrud "github.com/Servora-Kit/servora/crud/slice"
	svrk8s "github.com/Servora-Kit/servora/infra/k8s"
	k8scrud "github.com/Servora-Kit/servora/infra/k8s/crud"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type fakeCRSpec struct {
	DisplayName string
}

type fakeCRStatus struct {
	ObservedGeneration int64
	Conditions         []metav1.Condition
}

type fakeCR struct {
	metav1.ObjectMeta
	Spec   fakeCRSpec
	Status fakeCRStatus
}

func TestWithObjectMetaAndConditionStatusMapper(t *testing.T) {
	t.Parallel()

	m, err := crudmapper.NewResourceMapper[*nestedpb.DeliveryFixture, fakeCR](
		k8scrud.WithObjectMeta[*nestedpb.DeliveryFixture, fakeCR](func(cr *fakeCR) int64 {
			return cr.Status.ObservedGeneration
		}),
		k8scrud.WithConditionStatus(
			nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_TRUE,
			nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_FALSE,
			nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_UNKNOWN,
			nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_UNSPECIFIED,
		),
		crudmapper.WithStructPrefix("Spec", "Status"),
		crudmapper.WithResourceName(func(cr *fakeCR) (string, error) {
			return nestedpb.NewDeliveryFixtureName("p1", cr.Name).Format()
		}),
	)
	if err != nil {
		t.Fatalf("NewResourceMapper: %v", err)
	}

	now := time.Date(2026, 12, 23, 8, 30, 0, 0, time.UTC)
	cr := &fakeCR{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "app-1",
			UID:               types.UID("uid-abc"),
			ResourceVersion:   "17",
			Generation:        3,
			CreationTimestamp: metav1.NewTime(now),
		},
		Spec: fakeCRSpec{DisplayName: "App One"},
		Status: fakeCRStatus{
			ObservedGeneration: 2,
			Conditions: []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionFalse,
					Reason:             "Reconciling",
					Message:            "syncing target",
					LastTransitionTime: metav1.NewTime(now),
				},
			},
		},
	}

	dto, err := m.TryToDTO(cr)
	if err != nil {
		t.Fatalf("TryToDTO: %v", err)
	}
	if dto.GetName() != "projects/p1/deliveries/app-1" || dto.GetUid() != "uid-abc" || dto.GetEtag() != "17" {
		t.Fatalf("meta = %+v", dto)
	}
	if dto.GetGeneration() != 3 || dto.GetObservedGeneration() != 2 || !dto.GetReconciling() {
		t.Fatalf("generation/reconciling = (%d, %d, %v)", dto.GetGeneration(), dto.GetObservedGeneration(), dto.GetReconciling())
	}
	if dto.GetDisplayName() != "App One" || !dto.GetCreateTime().AsTime().Equal(now) {
		t.Fatalf("display/time = (%q, %v)", dto.GetDisplayName(), dto.GetCreateTime())
	}
	if len(dto.GetConditions()) != 1 || dto.GetConditions()[0].GetStatus() != nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_FALSE {
		t.Fatalf("conditions = %+v", dto.GetConditions())
	}
}

func TestOperationsGetCreateUpdateDeleteAndListNamespace(t *testing.T) {
	t.Parallel()

	scheme, err := svrk8s.NewScheme()
	if err != nil {
		t.Fatalf("NewScheme: %v", err)
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()

	ctx := t.Context()
	key1 := types.NamespacedName{Namespace: "ns-a", Name: "cm-1"}
	cm1 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cm-1",
			Namespace: "ns-a",
		},
		Data: map[string]string{"display_name": "Alpha"},
	}
	if err := k8scrud.Create(ctx, cl, cm1); err != nil {
		t.Fatalf("Create cm1: %v", err)
	}
	dupCM1 := cm1.DeepCopy()
	dupCM1.ResourceVersion = ""
	if err := k8scrud.Create(ctx, cl, dupCM1); !errors.Is(err, k8scrud.ErrAlreadyExists) {
		t.Fatalf("duplicate Create error = %v, want ErrAlreadyExists", err)
	}

	cm2 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cm-2",
			Namespace: "ns-a",
		},
		Data: map[string]string{"display_name": "Beta"},
	}
	if err := k8scrud.Create(ctx, cl, cm2); err != nil {
		t.Fatalf("Create cm2: %v", err)
	}

	var loaded corev1.ConfigMap
	if err := k8scrud.Get(ctx, cl, key1, &loaded); err != nil {
		t.Fatalf("Get cm1: %v", err)
	}

	// Update with mismatched etag fails with ErrEtagMismatch
	if err := k8scrud.Update(ctx, cl, key1, &corev1.ConfigMap{}, "stale-rv", func(c *corev1.ConfigMap) error {
		c.Data["display_name"] = "ShouldFail"
		return nil
	}); !errors.Is(err, k8scrud.ErrEtagMismatch) {
		t.Fatalf("Update stale etag error = %v, want ErrEtagMismatch", err)
	}

	// Update with matching etag succeeds
	var updated corev1.ConfigMap
	if err := k8scrud.Update(ctx, cl, key1, &updated, loaded.ResourceVersion, func(c *corev1.ConfigMap) error {
		c.Data["display_name"] = "Alpha Updated"
		return nil
	}); err != nil {
		t.Fatalf("Update matching etag: %v", err)
	}
	if updated.Data["display_name"] != "Alpha Updated" {
		t.Fatalf("updated data = %v", updated.Data)
	}

	// ListNamespace with AIP-160 filter and keyset pagination
	plan := corecrud.MustBuildResourcePlan[*nestedpb.DeliveryFixture](nestedpb.DeliveryFixtureCRUDDescriptor())
	listFields, err := slicecrud.NewListFields[corev1.ConfigMap](
		slicecrud.Bind(nestedpb.DeliveryFixtureFields.DisplayName, func(c corev1.ConfigMap) string {
			return c.Data["display_name"]
		}).Filter().Order(),
		slicecrud.DefaultOrder[corev1.ConfigMap](nestedpb.DeliveryFixtureFields.DisplayName, corecrud.OrderAscending),
		slicecrud.CursorKey("name", corecrud.OrderAscending, func(c corev1.ConfigMap) string { return c.Name }),
	)
	if err != nil {
		t.Fatalf("NewListFields: %v", err)
	}
	query, err := plan.PrepareList(corecrud.ListInput{
		Collection:   "projects/ns-a/deliveries",
		PageSize:     1,
		IncludeTotal: true,
	})
	if err != nil {
		t.Fatalf("PrepareList: %v", err)
	}
	var cmList corev1.ConfigMapList
	res, err := k8scrud.ListNamespace(
		ctx,
		cl,
		"ns-a",
		&cmList,
		func(l *corev1.ConfigMapList) []corev1.ConfigMap { return l.Items },
		query,
		listFields,
		[]byte("ns-a"),
	)
	if err != nil {
		t.Fatalf("ListNamespace: %v", err)
	}
	if total, ok := res.TotalSize(); !ok || total != 2 || len(res.Items()) != 1 || res.Items()[0].Name != "cm-1" || res.NextPageToken() == "" {
		t.Fatalf("ListNamespace page1 = (%+v, total=%d/%v, tok=%q)", res.Items(), total, ok, res.NextPageToken())
	}

	// Delete with pre-delete mutation (like cascade annotation) + finalizer
	if err := k8scrud.Update(ctx, cl, key1, &corev1.ConfigMap{}, "", func(c *corev1.ConfigMap) error {
		c.Finalizers = []string{"test.servora.dev/finalizer"}
		return nil
	}); err != nil {
		t.Fatalf("add finalizer: %v", err)
	}
	if err := k8scrud.Delete(ctx, cl, key1, &corev1.ConfigMap{},
		k8scrud.WithPreDeleteMutate(func(c *corev1.ConfigMap) error {
			if c.Annotations == nil {
				c.Annotations = map[string]string{}
			}
			c.Annotations["delete-policy"] = "cascade"
			return nil
		}),
	); err != nil {
		t.Fatalf("Delete with pre-delete mutate: %v", err)
	}
	var deleting corev1.ConfigMap
	if err := k8scrud.Get(ctx, cl, key1, &deleting); err != nil {
		t.Fatalf("Get deleting cm1: %v", err)
	}
	if deleting.Annotations["delete-policy"] != "cascade" || deleting.DeletionTimestamp.IsZero() {
		t.Fatalf("deleting cm1 = ann:%v del:%v", deleting.Annotations, deleting.DeletionTimestamp)
	}

	// Delete missing with allowMissing=true succeeds, allowMissing=false fails with ErrNotFound
	missingKey := types.NamespacedName{Namespace: "ns-a", Name: "missing"}
	if err := k8scrud.Delete(ctx, cl, missingKey, &corev1.ConfigMap{}, k8scrud.WithAllowMissing(true)); err != nil {
		t.Fatalf("Delete allowMissing: %v", err)
	}
	if err := k8scrud.Delete(ctx, cl, missingKey, &corev1.ConfigMap{}); !errors.Is(err, k8scrud.ErrNotFound) {
		t.Fatalf("Delete missing error = %v, want ErrNotFound", err)
	}
}
