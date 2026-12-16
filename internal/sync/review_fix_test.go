package sync_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/store"
)

// Review 12: synced messages keep their sent time as created_at so thread
// ordering is chronological, not insertion/random-id order.
func TestSyncMessagesKeepSentTimeAsCreatedAt(t *testing.T) {
	base := time.Date(2030, 3, 1, 10, 0, 0, 0, time.UTC)
	adapter := fixtureAdapter()
	adapter.messages = []pms.PMSMessage{
		// Deliberately out of order: the later message arrives first.
		{ExternalID: "order-2", ThreadExternalID: "thread-order", Direction: "outbound", Author: "host", Body: "second", Language: "en", SentAt: base.Add(time.Hour), PropertyExternalID: "prop-1"},
		{ExternalID: "order-1", ThreadExternalID: "thread-order", Direction: "inbound", Author: "guest", Body: "first", Language: "en", SentAt: base, PropertyExternalID: "prop-1"},
		{ExternalID: "order-3", ThreadExternalID: "thread-order", Direction: "inbound", Author: "guest", Body: "third", Language: "en", SentAt: base.Add(2 * time.Hour), PropertyExternalID: "prop-1"},
	}
	eachOwner(t, adapter, func(t *testing.T, e env) {
		integrationID := seedIntegration(t, e, tenantA, "a", "active")
		if _, err := e.svc.SyncIntegration(e.ctx, tenantA, integrationID); err != nil {
			t.Fatalf("SyncIntegration: %v", err)
		}
		var bodies []string
		var created []time.Time
		err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			rows, err := tx.Query(e.ctx, `
				SELECT m.body, m.created_at FROM messages m
				JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
				WHERE c.external_thread_id = 'thread-order'
				ORDER BY m.created_at ASC, m.id ASC`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var b string
				var ct time.Time
				if err := rows.Scan(&b, &ct); err != nil {
					return err
				}
				bodies = append(bodies, b)
				created = append(created, ct)
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		wantBodies := []string{"first", "second", "third"}
		wantTimes := []time.Time{base, base.Add(time.Hour), base.Add(2 * time.Hour)}
		if len(bodies) != 3 {
			t.Fatalf("synced bodies = %v, want %v", bodies, wantBodies)
		}
		for i := range wantBodies {
			if bodies[i] != wantBodies[i] {
				t.Errorf("order[%d] = %q, want %q (all: %v)", i, bodies[i], wantBodies[i], bodies)
			}
			if !created[i].Equal(wantTimes[i]) {
				t.Errorf("created_at[%d] = %v, want sent time %v", i, created[i], wantTimes[i])
			}
		}
	})
}
