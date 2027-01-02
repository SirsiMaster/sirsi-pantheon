package routerstore

import (
	"path/filepath"
	"testing"
)

func TestLegacySQLiteTextAndBlobPrune(t *testing.T) {
	for _, kind := range []string{"text", "blob"} {
		for _, scoped := range []bool{false, true} {
			name := kind
			if scoped {
				name += "-scoped"
			}
			t.Run(name, func(t *testing.T) {
				s, err := OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				var value any = `{"note":"old"}`
				if kind == "blob" {
					value = []byte(value.(string))
				}
				_, err = s.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`,
					"fixture", "lane", "closed", "2026-01-01", value, "host")
				if err != nil {
					t.Fatal(err)
				}
				var gotKind string
				if err := s.db.QueryRow(`SELECT typeof(payload) FROM threads WHERE thread_id=?`, "fixture").Scan(&gotKind); err != nil || gotKind != kind {
					t.Fatalf("fixture storage type: %s %v", gotKind, err)
				}
				var ok bool
				if scoped {
					ok, err = s.DeleteThreadCASScoped("fixture", "closed", "2026-01-01", "host", []string{"lane"})
				} else {
					ok, err = s.DeleteThreadCAS("fixture", "closed", "2026-01-01", "host")
				}
				if err != nil || !ok {
					t.Fatalf("eligible prune: %v %v", ok, err)
				}
			})
		}
	}
}

// A same-byte storage-class transition is still a changed observation.
func TestLegacySQLitePruneFenceDetectsTypeAndPayloadChanges(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after any
	}{
		{"text-to-blob", `{"x":1}`, []byte(`{"x":1}`)},
		{"blob-to-text", []byte(`{"x":1}`), `{"x":1}`},
		{"changed-blob", []byte(`{"x":1}`), []byte(`{"x":2}`)},
	} {
		for _, scoped := range []bool{false, true} {
			name := tc.name
			if scoped {
				name += "-scoped"
			}
			t.Run(name, func(t *testing.T) {
				s, err := OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				_, err = s.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`,
					"fixture", "lane", "closed", "2026-01-01", tc.before, "host")
				if err != nil {
					t.Fatal(err)
				}
				var payload []byte
				var class string
				query := `SELECT ` + s.boundedThreadPayloadExpr() + `,` + s.threadPayloadClassExpr()
				query += ` FROM threads WHERE thread_id=?`
				if err := s.db.QueryRow(query, "fixture").Scan(&payload, &class); err != nil {
					t.Fatal(err)
				}
				fence, fenceArgs := s.threadPayloadFence(payload, class)
				if _, err := s.db.Exec(`UPDATE threads SET payload=? WHERE thread_id=?`, tc.after, "fixture"); err != nil {
					t.Fatal(err)
				}
				args := append([]any{[]byte("{}"), "fixture", "closed", "2026-01-01", "host", "host"}, fenceArgs...)
				query = retireThreadSQL + fence
				if scoped {
					query += ` AND agent IN (?)`
					args = append(args, "lane")
				}
				result, err := s.db.Exec(query, args...)
				if err != nil {
					t.Fatal(err)
				}
				n, err := result.RowsAffected()
				if err != nil || n != 0 {
					t.Fatalf("stale fence applied: %d %v", n, err)
				}
			})
		}
	}
}
