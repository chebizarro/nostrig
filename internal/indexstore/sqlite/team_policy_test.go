package sqlite

import (
	"context"
	"strings"
	"testing"
)

// TestTeamPolicyTablesHoldNoSecretColumns proves the schema itself has nowhere
// to put a group key. A column named for key material would be a place a future
// change could quietly persist one, so the absence is asserted rather than
// assumed.
func TestTeamPolicyTablesHoldNoSecretColumns(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	forbidden := []string{"secret", "private_key", "epoch_key", "group_key", "ciphertext", "plaintext", "nsec", "bunker"}
	for _, table := range []string{"organization_projections", "team_projections", "role_grant_projections", "team_security_projections"} {
		rows, err := store.DB().QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		columns := []string{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			columns = append(columns, name)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(columns) == 0 {
			t.Fatalf("table %s has no columns; migration 10 did not apply", table)
		}
		for _, column := range columns {
			for _, needle := range forbidden {
				if strings.Contains(strings.ToLower(column), needle) {
					t.Fatalf("table %s column %q names secret material", table, column)
				}
			}
		}
	}
}
