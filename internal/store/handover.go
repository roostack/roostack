package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Handing the lab to another controller (docs/CONTROLLER-HANDOVER-PLAN.md):
// every server has a database, and the controller's also holds the lab's
// (people, sessions, servers, backups' records, monitoring...). The lab's
// part moves to the new controller, and each server keeps its own: its
// history, its backup runs, and its own settings (install hooks, scheduled
// tasks, OS updates, and the like).

// ownTables are each server's own records, which stay with it.
var ownTables = []string{"events", "backup_runs"}

// ownSettings start the keys of each server's own settings. A key that
// starts with none of them is the lab's.
var ownSettings = []string{
	"hooks.",          // install hooks, single sign-on hooks and scheduled tasks (node)
	"import.",         // bringing a service's data in (node)
	"photos.",         // photo migrations (node)
	"media.libraries", // the libraries mounted here (node)
	"media.views",     // the services that have a view of them (node)
	"images.",         // old images seen, and their clean-up (node)
	"installs",        // what installing is doing (node)
	"os.updates.",     // OS updates (osupdate)
	"host.changes.",   // changes to the host it knows about (osupdate)
	"roostack.series", // Roostack's series it accepted (osupdate)
	"backup.fence",    // the generation its backups are fenced at (backup)
}

// OwnSetting reports whether a settings key is the server's own rather
// than the lab's.
func OwnSetting(key string) bool {
	return slices.ContainsFunc(ownSettings, func(p string) bool { return strings.HasPrefix(key, p) })
}

// ownSettingSQL is OwnSetting in SQL, for a settings table's key column.
func ownSettingSQL(column string) string {
	var or []string
	for _, p := range ownSettings {
		or = append(or, fmt.Sprintf("substr(%s, 1, %d) = '%s'", column, len(p), p))
	}
	return "(" + strings.Join(or, " OR ") + ")"
}

// labTables are the tables that hold the lab's data: every table but the
// server's own and SQLite's.
func labTables(ctx context.Context, q querier, schema string) ([]string, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT name FROM %s.sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%%' ORDER BY name`, schema))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if !slices.Contains(ownTables, name) {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

// TakeLab replaces this database's lab data with the lab data of the
// database at path (a copy of the old controller's, made by Backup), and
// keeps this server's own: the new controller's step in a hand-over. Both
// must be at the same version, which they are when both servers run the
// same release.
func (s *Store) TakeLab(ctx context.Context, path string) error {
	return s.withoutForeignKeys(ctx, func(q *sql.Conn) error {
		if _, err := q.ExecContext(ctx, `ATTACH DATABASE ? AS lab`, "file:"+path+"?mode=ro"); err != nil {
			return fmt.Errorf("opening the old controller's database: %w", err)
		}
		defer q.ExecContext(context.Background(), `DETACH DATABASE lab`)
		var ours, theirs int
		if err := q.QueryRowContext(ctx, `PRAGMA main.user_version`).Scan(&ours); err != nil {
			return err
		}
		if err := q.QueryRowContext(ctx, `PRAGMA lab.user_version`).Scan(&theirs); err != nil {
			return err
		}
		if ours != theirs {
			return fmt.Errorf("the old controller's database is at version %d and this one at %d: both servers need the same release of Roostack", theirs, ours)
		}
		tables, err := labTables(ctx, q, "main")
		if err != nil {
			return err
		}
		tx, err := q.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, t := range tables {
			if t == "settings" {
				continue
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM main.%[1]s; INSERT INTO main.%[1]s SELECT * FROM lab.%[1]s`, t)); err != nil {
				return fmt.Errorf("%s: %w", t, err)
			}
		}
		own := ownSettingSQL("key")
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.settings WHERE NOT `+own+`;
			INSERT INTO main.settings SELECT * FROM lab.settings WHERE NOT `+own); err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		// AUTOINCREMENT's counters, so the lab's IDs stay unused.
		in := "'" + strings.Join(tables, "','") + "'"
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.sqlite_sequence WHERE name IN (`+in+`);
			INSERT INTO main.sqlite_sequence SELECT * FROM lab.sqlite_sequence WHERE name IN (`+in+`)`); err != nil {
			return fmt.Errorf("sqlite_sequence: %w", err)
		}
		return tx.Commit()
	})
}

// DropLab deletes the lab's data from this database, keeping the server's
// own: the old controller's last step in a hand-over, so that a server
// that's no longer the controller keeps no one's password hashes or
// sessions. VACUUM then rewrites the file without them.
func (s *Store) DropLab(ctx context.Context) error {
	err := s.withoutForeignKeys(ctx, func(q *sql.Conn) error {
		tables, err := labTables(ctx, q, "main")
		if err != nil {
			return err
		}
		tx, err := q.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, t := range tables {
			where := ""
			if t == "settings" {
				where = " WHERE NOT " + ownSettingSQL("key")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+t+where); err != nil {
				return fmt.Errorf("%s: %w", t, err)
			}
		}
		return tx.Commit()
	})
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `VACUUM`)
	return err
}

// SetServerDial says where the controller dials a server (Server.Dial).
func (s *Store) SetServerDial(ctx context.Context, id, dial string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET dial = ? WHERE id = ?`, dial, id)
	return err
}

// RewriteRepositories changes every backup's repository URL with
// rewrite: the main backups' and the copies'. A hand-over uses it when the
// old controller's store moves to another address.
func (s *Store) RewriteRepositories(ctx context.Context, rewrite func(string) string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"backup_targets", "backup_copies", "backup_runs"} {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT repository FROM `+table)
		if err != nil {
			return err
		}
		var repos []string
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				rows.Close()
				return err
			}
			repos = append(repos, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range repos {
			if to := rewrite(r); to != r {
				if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET repository = ? WHERE repository = ?`, to, r); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

// querier is a database or one of its connections.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// HandOverServers changes the servers table of a copy of the old
// controller's database for the new one: next is no longer one of the
// servers (it's the controller), and old is (a node now, with the address
// next leaves).
func (s *Store) HandOverServers(ctx context.Context, next string, old Server) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, next)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("%s isn't one of the lab's servers", next)
	}
	if old.JoinedAt.IsZero() {
		old.JoinedAt = time.Now()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO servers (id, name, addr, public_key, joined_at, cert_serial, prev_serial, cert_expires, dial)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?)`, old.ID, old.Name, old.Addr, old.PublicKey, old.JoinedAt.Unix(), old.CertSerial,
		unixOrZero(old.CertExpires), old.Dial); err != nil {
		return err
	}
	// Join codes name the old controller and its key, so none survives.
	if _, err := tx.ExecContext(ctx, `DELETE FROM join_codes`); err != nil {
		return err
	}
	return tx.Commit()
}

// withoutForeignKeys runs fn on one connection with foreign keys off,
// since whole tables are replaced in any order, and turns them on again.
func (s *Store) withoutForeignKeys(ctx context.Context, fn func(q *sql.Conn) error) error {
	c, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer c.ExecContext(context.Background(), `PRAGMA foreign_keys = ON`)
	if err := fn(c); err != nil {
		return err
	}
	// Nothing left pointing nowhere.
	rows, err := c.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("the lab's data doesn't hold together (a foreign key check failed)")
	}
	return rows.Err()
}
