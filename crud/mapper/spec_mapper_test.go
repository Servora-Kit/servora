package mapper_test

import (
	"testing"
	"time"

	crudmapper "github.com/Servora-Kit/servora/crud/mapper"
	"github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	"google.golang.org/protobuf/proto"
)

type fixtureSourceSpec struct {
	ConnectionRef string
	ContextDir    string
}

type fixtureTargetSpec struct {
	Environment string
	RepoURL     string
	AutoSync    *bool
}

type fixtureDeliverySpec struct {
	DisplayName string
	Source      *fixtureSourceSpec
	Targets     []fixtureTargetSpec
}

type fixtureCondition struct {
	Type               string
	Status             string
	Reason             string
	Message            string
	LastTransitionTime time.Time
}

type fixtureDeliveryStatus struct {
	ObservedGeneration int64
	Conditions         []fixtureCondition
}

type fixtureObjectMeta struct {
	Name            string
	UID             string
	ResourceVersion string
	Generation      int64
	CreationTime    time.Time
}

type fixtureCR struct {
	Meta   fixtureObjectMeta
	Spec   fixtureDeliverySpec
	Status fixtureDeliveryStatus
}

func TestResourceMapperHierarchicalPrefixesAndRepeatedSlices(t *testing.T) {
	t.Parallel()

	statusFromStorage := func(raw string) (nestedpb.FixtureConditionStatus, error) {
		switch raw {
		case "True":
			return nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_TRUE, nil
		case "False":
			return nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_FALSE, nil
		case "Unknown":
			return nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_UNKNOWN, nil
		default:
			return nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_UNSPECIFIED, nil
		}
	}

	m, err := crudmapper.NewResourceMapper[*nestedpb.DeliveryFixture, fixtureCR](
		crudmapper.WithEnum(statusFromStorage),
		crudmapper.WithStructPrefix("Spec", "Status"),
		crudmapper.WithFieldMapping("Meta.UID", nestedpb.DeliveryFixtureFields.Uid),
		crudmapper.WithFieldMapping("Meta.ResourceVersion", nestedpb.DeliveryFixtureFields.Etag),
		crudmapper.WithFieldMapping("Meta.Generation", nestedpb.DeliveryFixtureFields.Generation),
		crudmapper.WithFieldMapping("Meta.CreationTime", nestedpb.DeliveryFixtureFields.CreateTime),
		crudmapper.WithResourceName(func(cr *fixtureCR) (string, error) {
			return nestedpb.NewDeliveryFixtureName("proj-1", cr.Meta.Name).Format()
		}),
	)
	if err != nil {
		t.Fatalf("NewResourceMapper hierarchical: %v", err)
	}

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	autoSync := true
	cr := &fixtureCR{
		Meta: fixtureObjectMeta{
			Name:            "web-api",
			UID:             "uid-1",
			ResourceVersion: "42",
			Generation:      3,
			CreationTime:    now,
		},
		Spec: fixtureDeliverySpec{
			DisplayName: "Web API",
			Source: &fixtureSourceSpec{
				ConnectionRef: "main-repo",
				ContextDir:    "cmd/api",
			},
			Targets: []fixtureTargetSpec{
				{Environment: "dev", RepoURL: "https://git.example/deploy", AutoSync: &autoSync},
			},
		},
		Status: fixtureDeliveryStatus{
			ObservedGeneration: 3,
			Conditions: []fixtureCondition{
				{
					Type:               "Ready",
					Status:             "True",
					Reason:             "Reconciled",
					Message:            "all targets ready",
					LastTransitionTime: now,
				},
			},
		},
	}

	dto, err := m.TryToDTO(cr)
	if err != nil {
		t.Fatalf("TryToDTO: %v", err)
	}
	if dto.GetName() != "projects/proj-1/deliveries/web-api" || dto.GetUid() != "uid-1" || dto.GetEtag() != "42" {
		t.Fatalf("meta fields = %+v", dto)
	}
	if dto.GetDisplayName() != "Web API" || dto.GetSource().GetConnectionRef() != "main-repo" || dto.GetSource().GetContextDir() != "cmd/api" {
		t.Fatalf("spec fields = %+v", dto)
	}
	if len(dto.GetTargets()) != 1 || dto.GetTargets()[0].GetRepoUrl() != "https://git.example/deploy" || !dto.GetTargets()[0].GetAutoSync() {
		t.Fatalf("targets = %+v", dto.GetTargets())
	}
	if len(dto.GetConditions()) != 1 || dto.GetConditions()[0].GetStatus() != nestedpb.FixtureConditionStatus_FIXTURE_CONDITION_STATUS_TRUE {
		t.Fatalf("conditions = %+v", dto.GetConditions())
	}
	if dto.GetObservedGeneration() != 3 || !dto.GetCreateTime().AsTime().Equal(now) {
		t.Fatalf("status/time = obs:%d ct:%v", dto.GetObservedGeneration(), dto.GetCreateTime().AsTime())
	}
}

func TestSpecMapperConvertsAndValidatesCompleteness(t *testing.T) {
	t.Parallel()

	sm, err := crudmapper.NewSpecMapper[*nestedpb.DeliveryFixture, fixtureDeliverySpec]()
	if err != nil {
		t.Fatalf("NewSpecMapper: %v", err)
	}

	dto := &nestedpb.DeliveryFixture{
		DisplayName: proto.String("Web API"),
		Source: &nestedpb.SourceBinding{
			ConnectionRef: proto.String("repo-a"),
			ContextDir:    proto.String("services/web"),
		},
		Targets: []*nestedpb.TargetBinding{
			{
				Environment: proto.String("prod"),
				RepoUrl:     proto.String("https://git.example/ops"),
				AutoSync:    proto.Bool(false),
			},
		},
	}

	spec, err := sm.TryToSpec(dto)
	if err != nil {
		t.Fatalf("TryToSpec: %v", err)
	}
	if spec.DisplayName != "Web API" || spec.Source == nil || spec.Source.ConnectionRef != "repo-a" || spec.Source.ContextDir != "services/web" {
		t.Fatalf("spec = %+v", spec)
	}
	if len(spec.Targets) != 1 || spec.Targets[0].Environment != "prod" || spec.Targets[0].RepoURL != "https://git.example/ops" || spec.Targets[0].AutoSync == nil || *spec.Targets[0].AutoSync {
		t.Fatalf("spec.Targets = %+v", spec.Targets)
	}

	// Mutating DTO pointer after conversion must not mutate Spec pointer.
	*dto.Targets[0].AutoSync = true
	if *spec.Targets[0].AutoSync {
		t.Fatal("SpecMapper aliased bool pointer from DTO")
	}

	// Missing field in DTO must fail at NewSpecMapper construction time unless ignored.
	type specWithExtra struct {
		DisplayName string
		InternalRef string
	}
	if _, err := crudmapper.NewSpecMapper[*nestedpb.DeliveryFixture, specWithExtra](); err == nil {
		t.Fatal("NewSpecMapper accepted unmapped exported Spec field")
	}
	if _, err := crudmapper.NewSpecMapper[*nestedpb.DeliveryFixture, specWithExtra](
		crudmapper.WithSpecIgnoreFields("InternalRef"),
	); err != nil {
		t.Fatalf("NewSpecMapper with WithSpecIgnoreFields failed: %v", err)
	}
}
