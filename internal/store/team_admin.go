package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/search"
)

// TeamRule says which patients a team has, besides those that are listed for it. The references are
// to organisations and places of the tenant, such as "Location/ward-3".
type TeamRule struct {
	Organization []string // patients who belong to one of these
	Visit        []string // patients with a visit at one of these that has not ended
	CareTeam     []string // patients with an active care team of one of these
	KeepDays     int      // how long the team still reaches a patient after that has ended
	NewPatients  bool     // members may register patients, who then join the team

	EmergencyHours int // how long members reach a patient whom they ask for in an emergency; 0 if they may not
}

func (r *TeamRule) sources() []struct {
	kind    string
	targets *[]string
	types   []string
} {
	return []struct {
		kind    string
		targets *[]string
		types   []string
	}{
		{search.TieOrganization, &r.Organization, []string{"Organization"}},
		{search.TieVisit, &r.Visit, []string{"Location", "Organization"}},
		{search.TieCareTeam, &r.CareTeam, []string{"Organization"}},
	}
}

// TeamInfo describes a team, with how many users and patients are listed for it.
type TeamInfo struct {
	Name string
	TeamRule
	Users, Patients int
}

// TeamUser names a user by their login server and the "sub" claim in their tokens.
type TeamUser struct{ Issuer, User string }

// TeamMembers describes a team, with the users and patients that are listed for it.
type TeamMembers struct {
	Name string
	TeamRule
	Users    []TeamUser
	Patients []string
}

// TeamChange has what to add to a team or take away.
type TeamChange struct {
	AddUsers, RemoveUsers       []TeamUser
	AddPatients, RemovePatients []string
}

// teamDetails are the sources, users and patients of a team t.
const teamDetails = `
	(SELECT coalesce(jsonb_agg(jsonb_build_object('Kind', kind, 'Target', target) ORDER BY kind, target), '[]') FROM access_team_source s WHERE s.tenant_id = $1 AND s.team_id = t.team_id),
	(SELECT coalesce(jsonb_agg(jsonb_build_object('Issuer', issuer, 'Subject', subject) ORDER BY issuer, subject), '[]') FROM access_team_user m JOIN access_user u USING (tenant_id, user_id)
		WHERE m.tenant_id = $1 AND m.team_id = t.team_id),
	ARRAY(SELECT r.id FROM access_team_patient p JOIN resource r ON r.tenant_id = $1 AND r.rid = p.patient_rid WHERE p.tenant_id = $1 AND p.team_id = t.team_id ORDER BY r.id)`

func (r *TeamRule) read(sources []byte) error {
	var list []teamSource
	if err := json.Unmarshal(sources, &list); err != nil {
		return err
	}
	for _, k := range r.sources() {
		*k.targets = []string{}
		for _, s := range list {
			if s.Kind == k.kind {
				*k.targets = append(*k.targets, s.Target)
			}
		}
	}
	return nil
}

// SetTeam makes a team, or replaces its rule. Users and patients who are listed stay.
func SetTeam(ctx context.Context, conn *pgx.Conn, slug, name string, r TeamRule) error {
	if name == "" || len([]rune(name)) > 128 || strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl) {
		return refuse("a team needs a name of at most 128 characters")
	}
	if r.KeepDays < 0 || r.KeepDays > 365 {
		return refuse("the number of days must be between 0 and 365")
	}
	if r.EmergencyHours < 0 || r.EmergencyHours > 72 {
		return refuse("the number of hours for an emergency must be between 0 and 72")
	}
	return changeTeam(ctx, conn, slug, "team-set", name, nil, func(tx pgx.Tx, tenant int) error {
		var id int
		err := tx.QueryRow(ctx, `INSERT INTO access_team (tenant_id, name, keep_days, new_patients, emergency_hours) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant_id, name) DO UPDATE SET keep_days = excluded.keep_days, new_patients = excluded.new_patients, emergency_hours = excluded.emergency_hours RETURNING team_id`,
			tenant, name, r.KeepDays, r.NewPatients, r.EmergencyHours).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM access_team_source WHERE tenant_id = $1 AND team_id = $2`, tenant, id); err != nil {
			return err
		}
		for _, k := range r.sources() {
			for _, target := range *k.targets {
				typ, resource, _ := strings.Cut(target, "/")
				if !slices.Contains(k.types, typ) {
					return refuse("%q must be a reference such as %s/1", target, k.types[0])
				}
				tag, err := tx.Exec(ctx, `INSERT INTO access_team_source (tenant_id, team_id, kind, target)
					SELECT $1, $2, $3, res_type || '/' || id FROM resource WHERE tenant_id = $1 AND res_type = $4 AND id = $5 AND NOT deleted
					ON CONFLICT (tenant_id, team_id, kind, target) DO UPDATE SET kind = excluded.kind`, tenant, id, k.kind, typ, resource)
				if err != nil {
					return err
				} else if tag.RowsAffected() == 0 { // probably misspelled, and then the team would have no patients
					return refuse("there is no %s", target)
				}
			}
		}
		return nil
	})
}

// ChangeTeam adds and removes users and patients, all or none.
func ChangeTeam(ctx context.Context, conn *pgx.Conn, slug, name string, c TeamChange) error {
	if len(c.AddUsers)+len(c.RemoveUsers)+len(c.AddPatients)+len(c.RemovePatients) == 0 {
		return refuse("say which users or patients to add or remove")
	}
	about := slices.Concat(c.AddPatients, c.RemovePatients)
	what := name
	for _, u := range c.AddUsers {
		what += " add=" + u.User + " issuer=" + u.Issuer
	}
	for _, u := range c.RemoveUsers {
		what += " remove=" + u.User + " issuer=" + u.Issuer
	}
	return changeTeam(ctx, conn, slug, "team-change", what, about, func(tx pgx.Tx, tenant int) error {
		id, err := findTeam(ctx, tx, tenant, name)
		if err != nil {
			return err
		}
		for _, u := range c.AddUsers {
			if u.User == "" {
				return refuse("name the user")
			}
			user, all, err := accessUser(ctx, tx, tenant, AccessKey{slug, u.Issuer, u.User}, false)
			if err != nil {
				return err
			} else if all {
				return errAllPatients
			}
			if _, err := tx.Exec(ctx, `INSERT INTO access_team_user (tenant_id, team_id, user_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, tenant, id, user); err != nil {
				return err
			}
		}
		for _, u := range c.RemoveUsers {
			_, err := tx.Exec(ctx, `DELETE FROM access_team_user WHERE tenant_id = $1 AND team_id = $2 AND user_id =
				(SELECT user_id FROM access_user WHERE tenant_id = $1 AND issuer = $3 AND subject = $4)`, tenant, id, u.Issuer, u.User)
			if err != nil {
				return err
			}
		}
		if len(c.AddPatients) > 0 {
			if err := findPatients(ctx, tx, tenant, c.AddPatients); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO access_team_patient (tenant_id, team_id, patient_rid)
				SELECT $1, $2, rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($3) ON CONFLICT DO NOTHING`, tenant, id, c.AddPatients)
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM access_team_patient WHERE tenant_id = $1 AND team_id = $2 AND patient_rid IN (
			SELECT rid FROM resource WHERE tenant_id = $1 AND res_type = 'Patient' AND id = ANY($3))`, tenant, id, c.RemovePatients)
		return err
	})
}

// DeleteTeam removes a team. Its users keep their own lists and other teams, and reach nothing more.
func DeleteTeam(ctx context.Context, conn *pgx.Conn, slug, name string) error {
	return changeTeam(ctx, conn, slug, "team-delete", name, nil, func(tx pgx.Tx, tenant int) error {
		id, err := findTeam(ctx, tx, tenant, name)
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM access_team WHERE tenant_id = $1 AND team_id = $2`, tenant, id)
		}
		return err
	})
}

// ReadableText reports whether a text that somebody wrote can be saved and shown.
func ReadableText(s string, most int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= most && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' })
}

// ListTeams returns all teams.
func ListTeams(ctx context.Context, conn *pgx.Conn, slug string) (list []TeamInfo, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		rows, err := tx.Query(ctx, `SELECT name, keep_days, new_patients, emergency_hours, sources, jsonb_array_length(users), cardinality(patients)
			FROM (SELECT t.name, t.keep_days, t.new_patients, t.emergency_hours, `+teamDetails+` FROM access_team t WHERE t.tenant_id = $1) x (name, keep_days, new_patients, emergency_hours, sources, users, patients)
			ORDER BY name`, tenant)
		if err != nil {
			return err
		}
		var x TeamInfo
		var sources []byte
		_, err = pgx.ForEachRow(rows, []any{&x.Name, &x.KeepDays, &x.NewPatients, &x.EmergencyHours, &sources, &x.Users, &x.Patients}, func() error {
			err := x.read(sources)
			list = append(list, x)
			return err
		})
		return err
	})
	return list, err
}

// ShowTeam returns one team. This is audited, because it names patients.
func ShowTeam(ctx context.Context, conn *pgx.Conn, slug, name string) (x TeamMembers, err error) {
	err = asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		id, err := findTeam(ctx, tx, tenant, name)
		if err != nil {
			return err
		}
		var sources, users []byte
		err = tx.QueryRow(ctx, `SELECT t.name, t.keep_days, t.new_patients, t.emergency_hours, `+teamDetails+` FROM access_team t WHERE t.tenant_id = $1 AND t.team_id = $2`, tenant, id).
			Scan(&x.Name, &x.KeepDays, &x.NewPatients, &x.EmergencyHours, &sources, &users, &x.Patients)
		if err != nil {
			return err
		}
		var members []teamMember
		if err := errors.Join(x.read(sources), json.Unmarshal(users, &members)); err != nil {
			return err
		}
		for _, m := range members {
			x.Users = append(x.Users, TeamUser{m.Issuer, m.Subject})
		}
		return commandAudit(ctx, tx, tenant, "team-show", name, x.Patients...)
	})
	return x, err
}

func changeTeam(ctx context.Context, conn *pgx.Conn, slug, action, what string, patients []string, fn func(tx pgx.Tx, tenant int) error) error {
	err := asTenant(ctx, conn, slug, func(tx pgx.Tx, tenant int) error {
		if err := fn(tx, tenant); err != nil {
			return err
		}
		return commandAudit(ctx, tx, tenant, action, what, patients...)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22021" { // a zero byte in some text
		return refuse("a name holds a character that is not allowed")
	}
	return err
}

func findTeam(ctx context.Context, tx pgx.Tx, tenant int, name string) (id int, err error) {
	err = tx.QueryRow(ctx, `SELECT team_id FROM access_team WHERE tenant_id = $1 AND name = $2 FOR UPDATE`, tenant, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = &database.Refusal{Message: "there is no such team", Missing: true}
	}
	return id, err
}
