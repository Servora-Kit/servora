package crud

import (
	"fmt"
	"strings"
	"testing"

	"entgo.io/ent"
	"github.com/Servora-Kit/servora/crud/mapper/testdata/nestedpb"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

func TestClearHelperDefaultsSameNameNullableField(t *testing.T) {
	t.Parallel()

	helper, err := NewClearHelper()
	if err != nil {
		t.Fatalf("NewClearHelper: %v", err)
	}
	mutation := newFakeClearMutation("nickname")
	resource := &examplev1.User{}
	if err := helper.Apply(resource, &fieldmaskpb.FieldMask{Paths: []string{"nickname"}}, mutation); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, want := strings.Join(mutation.cleared, ","), "nickname"; got != want {
		t.Fatalf("cleared = %q, want %q", got, want)
	}

	mutation = newFakeClearMutation("nickname")
	resource.Nickname = new("present")
	if err := helper.Apply(resource, &fieldmaskpb.FieldMask{Paths: []string{"nickname"}}, mutation); err != nil {
		t.Fatalf("Apply present: %v", err)
	}
	if len(mutation.cleared) != 0 {
		t.Fatalf("present field was cleared: %v", mutation.cleared)
	}
}

func TestClearHelperSupportsRenameValueAndCustom(t *testing.T) {
	t.Parallel()

	helper, err := NewClearHelper(
		RenameClear(examplev1.UserFields.Email, "contact_email"),
		ClearValue(examplev1.UserFields.DisplayName, ""),
		ClearCustom(examplev1.UserFields.Nickname, func(mutation *fakeClearMutation) error {
			mutation.customCalled = true
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("NewClearHelper: %v", err)
	}
	mutation := newFakeClearMutation("contact_email")
	resource := &examplev1.User{}
	mask := &fieldmaskpb.FieldMask{Paths: []string{"email", "display_name", "nickname"}}
	if err := helper.Apply(resource, mask, mutation); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, want := strings.Join(mutation.cleared, ","), "contact_email"; got != want {
		t.Fatalf("cleared = %q, want %q", got, want)
	}
	if got, ok := mutation.fields["display_name"]; !ok || got != "" {
		t.Fatalf("display_name ClearValue was not applied: %#v", mutation.fields)
	}
	if !mutation.customCalled {
		t.Fatal("ClearCustom was not invoked")
	}

	nestedHelper, err := NewClearHelper(
		RenameClearValue(nestedpb.AccountUpdateFields.ProfileBio, "bio_col", ""),
	)
	if err != nil {
		t.Fatalf("NewClearHelper nested: %v", err)
	}
	nestedMutation := newFakeClearMutation()
	if err := nestedHelper.Apply(&nestedpb.Account{}, &fieldmaskpb.FieldMask{Paths: []string{"profile.bio"}}, nestedMutation); err != nil {
		t.Fatalf("Apply nested RenameClearValue: %v", err)
	}
	if got, ok := nestedMutation.fields["bio_col"]; !ok || got != "" {
		t.Fatalf("nested RenameClearValue not applied: %#v", nestedMutation.fields)
	}
}

func TestClearHelperFailsBeforeSaveWhenClearIsUnsupported(t *testing.T) {
	t.Parallel()

	helper, err := NewClearHelper()
	if err != nil {
		t.Fatalf("NewClearHelper: %v", err)
	}
	mutation := newFakeClearMutation("nickname")
	err = helper.Apply(&examplev1.User{}, &fieldmaskpb.FieldMask{Paths: []string{"email"}}, mutation)
	if err == nil || !strings.Contains(err.Error(), "same-name Ent field") {
		t.Fatalf("Apply error = %v, want unsupported same-name clear", err)
	}
	if _, err := NewClearHelper(ClearValue(nestedpb.AccountUpdateFields.ProfileBio, "")); err == nil {
		t.Fatal("ClearValue accepted nested path without RenameClearValue")
	}
}

func TestClearHelperRejectsUnnormalizedOrPresenceLessMask(t *testing.T) {
	t.Parallel()

	helper, err := NewClearHelper()
	if err != nil {
		t.Fatalf("NewClearHelper: %v", err)
	}
	mutation := newFakeClearMutation("nickname")
	for _, test := range []struct {
		name string
		mask *fieldmaskpb.FieldMask
		want string
	}{
		{name: "wildcard", mask: &fieldmaskpb.FieldMask{Paths: []string{"*"}}, want: "still contains wildcard"},
		{name: "no presence", mask: &fieldmaskpb.FieldMask{Paths: []string{"etag"}}, want: "has no Proto presence"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := helper.Apply(&examplev1.User{}, test.mask, mutation)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Apply error = %v, want containing %q", err, test.want)
			}
		})
	}
}

type fakeClearMutation struct {
	clearable    map[string]struct{}
	cleared      []string
	fields       map[string]ent.Value
	customCalled bool
}

func newFakeClearMutation(clearable ...string) *fakeClearMutation {
	fields := make(map[string]struct{}, len(clearable))
	for _, field := range clearable {
		fields[field] = struct{}{}
	}
	return &fakeClearMutation{
		clearable: fields,
		fields:    make(map[string]ent.Value),
	}
}

func (mutation *fakeClearMutation) ClearField(field string) error {
	if _, ok := mutation.clearable[field]; !ok {
		return fmt.Errorf("unknown nullable field %s", field)
	}
	mutation.cleared = append(mutation.cleared, field)
	return nil
}

func (mutation *fakeClearMutation) SetField(field string, value ent.Value) error {
	mutation.fields[field] = value
	return nil
}
