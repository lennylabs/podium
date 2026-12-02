package vector_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/vector"
)

// silentListener accepts connections and never answers, as a stale
// PODIUM_PGVECTOR_DSN that names a host behind a firewall does.
func silentListener(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return "postgres://nobody@" + ln.Addr().String() + "/none?sslmode=disable"
}

// Spec: §13.12 — a connection string that does not parse fails both opens
// before any connection.
func TestPgVector_OpenRejectsAnInvalidConnectionString(t *testing.T) {
	const bad = "postgres://nobody@127.0.0.1:5432/none?sslmode=nonsense"
	_, openErr := vector.OpenPgVector(vector.PgVectorConfig{DSN: bad, Dimensions: 4})
	_, keysErr := vector.OpenPgVectorForKeys(context.Background(), bad)
	if openErr == nil || keysErr == nil {
		t.Errorf("open %v, open for the key migration %v; want both refused", openErr, keysErr)
	}
}

// Spec: §13.12 — PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS bounds the connection
// as well as the schema setup: the open of pgvector and the migration-only
// open of a database that accepts the connection and never answers fail by
// the deadline rather than waiting for the operating system's TCP timeout.
func TestPgVector_ConnectionIsBounded(t *testing.T) {
	dsn := silentListener(t)
	type result struct {
		name string
		err  error
	}
	results := make(chan result, 2)
	go func() {
		_, err := vector.OpenPgVector(vector.PgVectorConfig{DSN: dsn, Dimensions: 4, SetupTimeout: 300 * time.Millisecond})
		results <- result{"open", err}
	}()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, err := vector.OpenPgVectorForKeys(ctx, dsn)
		results <- result{"open for the key migration", err}
	}()
	deadline := time.After(10 * time.Second)
	for range 2 {
		select {
		case r := <-results:
			if r.err == nil {
				t.Errorf("%s of a database that never answers succeeded", r.name)
			}
		case <-deadline:
			t.Fatal("an open of a database that never answers was still waiting after 10s")
		}
	}
}
