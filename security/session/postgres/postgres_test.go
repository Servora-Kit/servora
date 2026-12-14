package postgres_test

import (
	"database/sql"
	"testing"
	"time"

	sessionpb "github.com/Servora-Kit/servora/api/go/servora/security/session/v1"
	sessionpostgres "github.com/Servora-Kit/servora/security/session/postgres"
	_ "github.com/mattn/go-sqlite3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

func validSessionConfig() *sessionpb.Session {
	return &sessionpb.Session{
		Lifetime:    durationpb.New(time.Hour),
		IdleTimeout: durationpb.New(10 * time.Minute),
		Cookie: &sessionpb.Cookie{
			Name:     proto.String("__Host-sid"),
			Path:     proto.String("/"),
			SameSite: sessionpb.SameSite_SAME_SITE_LAX,
			Secure:   proto.Bool(true),
			HttpOnly: proto.Bool(true),
		},
	}
}

func TestNewValidationAndCleanup(t *testing.T) {
	if _, _, err := sessionpostgres.New(validSessionConfig(), nil); err == nil {
		t.Fatal("expected nil db to fail")
	}

	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	badCfg := &sessionpb.Session{
		Lifetime: durationpb.New(-time.Second),
		Cookie:   &sessionpb.Cookie{Name: proto.String("__Host-test")},
	}
	if _, _, err := sessionpostgres.New(badCfg, db); err == nil {
		t.Fatal("expected invalid session config to fail")
	}

	manager, cleanup, err := sessionpostgres.New(validSessionConfig(), db)
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}
	if manager == nil || cleanup == nil {
		t.Fatal("New() returned nil manager or cleanup")
	}
	cleanup()
}
