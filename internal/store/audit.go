package store

import (
	"context"
	"net/netip"
	"slices"
)

// AuditEntry says who did what. Audit records are themselves patient data.
type AuditEntry struct {
	RequestID    string
	Issuer       string
	Subject      string
	ClientID     string
	SourceIP     netip.Addr
	Action       string // such as "read" or "update"
	Outcome      string // "success", "denied" or "error"
	ResourceType string
	ResourceID   string
	Version      int64
	Query        string   // what was searched for
	Patients     []string // ids of the patients concerned
}

// Audit saves an audit record in this transaction. If the transaction fails, so does the record.
func (t *Tx) Audit(ctx context.Context, e AuditEntry) error {
	var ip *netip.Addr
	if e.SourceIP.IsValid() {
		ip = &e.SourceIP
	}
	var teams []string // nil if they made no difference
	for _, x := range t.access.teams {
		teams = append(teams, x.name)
	}
	emergency := slices.ContainsFunc(e.Patients, func(id string) bool { return slices.Contains(t.access.emergencies, id) })
	_, err := t.tx.Exec(ctx, `
		WITH event AS (
			INSERT INTO audit_event (tenant_id, request_id, issuer, subject, client_id, source_ip,
				action, outcome, res_type, res_id, version_id, query, teams, emergency)
			VALUES ($1, $2, $3, $4, nullif($5, ''), $6, $7, $8, nullif($9, ''), nullif($10, ''), nullif($11::bigint, 0), nullif($13, ''), $14, $15)
			RETURNING tenant_id, occurred_at, audit_id
		)
		INSERT INTO audit_patient (tenant_id, occurred_at, audit_id, patient_id)
		SELECT DISTINCT event.*, p FROM event, unnest($12::text[]) p`,
		t.tenant, e.RequestID, e.Issuer, e.Subject, e.ClientID, ip,
		e.Action, e.Outcome, e.ResourceType, e.ResourceID, e.Version, e.Patients, e.Query, teams, emergency)
	return err
}
