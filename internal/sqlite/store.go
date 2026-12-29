package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	sqlite3 "github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	db *sql.DB
}

func Open(ctx context.Context, path string) (domain.Store, error) {
	if path == "" {
		return nil, fmt.Errorf("empty database path")
	}
	var databaseURL string
	if path == ":memory:" {
		databaseURL = "file::memory:"
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		databaseURL = (&url.URL{Scheme: "file", Path: absolute}).String()
	}
	databaseURL += "?_pragma=busy_timeout%28250%29&_pragma=foreign_keys%281%29"
	db, err := sql.Open("sqlite3", databaseURL)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &Store{db: db}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := store.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func (store *Store) Close() error                          { return store.db.Close() }
func (store *Store) PingContext(ctx context.Context) error { return store.db.PingContext(ctx) }

func (store *Store) migrate(ctx context.Context) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY)"); err != nil {
		return err
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	rows, err := tx.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return err
	}
	applied := make(map[string]bool)
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return err
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	known := make(map[string]bool)
	for _, name := range names {
		known[name] = true
	}
	for name := range applied {
		if !known[name] {
			return fmt.Errorf("unknown migration %q", name)
		}
	}
	for _, name := range names {
		if applied[name] {
			continue
		}
		content, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, string(content)); err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO schema_migrations(version) VALUES (?)", name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (store *Store) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.transaction(ctx, false, fn)
}

func (store *Store) Read(ctx context.Context, fn func(domain.Repository) error) error {
	return store.transaction(ctx, true, fn)
}

func (store *Store) transaction(ctx context.Context, readOnly bool, fn func(domain.Repository) error) error {
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return transactionError(ctx, err)
	}
	defer tx.Rollback()
	if err := fn(&repository{tx: tx, readOnly: readOnly}); err != nil {
		return transactionError(ctx, err)
	}
	return transactionError(ctx, tx.Commit())
}

func transactionError(ctx context.Context, err error) error {
	if err != nil && errors.Is(err, sqlite3.BUSY) && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	return err
}

type repository struct {
	tx       *sql.Tx
	readOnly bool
}

func validUser(user domain.UserID) error {
	if user == "" {
		return fmt.Errorf("%w: empty user", domain.ErrValidation)
	}
	return nil
}

func (repo *repository) writable(user domain.UserID) error {
	if err := validUser(user); err != nil {
		return err
	}
	if repo.readOnly {
		return domain.ErrReadOnly
	}
	return nil
}

func (repo *repository) DeleteUserData(ctx context.Context, user domain.UserID) error {
	if err := repo.writable(user); err != nil {
		return err
	}
	if _, err := repo.tx.ExecContext(ctx, "DELETE FROM bookings WHERE user_id = ?", user); err != nil {
		return err
	}
	_, err := repo.tx.ExecContext(ctx, "DELETE FROM activities WHERE user_id = ?", user)
	return err
}

type scanner interface{ Scan(...any) error }

func scanActivity(row scanner) (domain.Activity, error) {
	var activity domain.Activity
	err := row.Scan(&activity.ID, &activity.ProjectName, &activity.ActivityName, &activity.ProjectID, &activity.ActivityID, &activity.Hidden)
	return activity, err
}

func scanBooking(row scanner) (domain.Booking, error) {
	var booking domain.Booking
	var end sql.NullInt64
	err := row.Scan(&booking.ID, &booking.Day, &booking.Start, &end, &booking.ActivityID, &booking.Comment)
	if err == nil && end.Valid {
		minute := domain.MinuteOfDay(end.Int64)
		booking.End = &minute
	}
	return booking, err
}

func (repo *repository) missing(ctx context.Context, table string, user domain.UserID, id int64) error {
	var owner string
	err := repo.tx.QueryRowContext(ctx, "SELECT user_id FROM "+table+" WHERE id = ?", id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return err
	}
	if owner != string(user) {
		return domain.ErrForbidden
	}
	return domain.ErrNotFound
}

func (repo *repository) ListActivities(ctx context.Context, user domain.UserID, includeHidden bool) ([]domain.Activity, error) {
	if err := validUser(user); err != nil {
		return nil, err
	}
	rows, err := repo.tx.QueryContext(ctx, "SELECT id, project_name, activity_name, project_id, activity_id, hidden FROM activities WHERE user_id = ? AND (? OR hidden = 0) ORDER BY id", user, includeHidden)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	activities := make([]domain.Activity, 0)
	for rows.Next() {
		activity, err := scanActivity(rows)
		if err != nil {
			return nil, err
		}
		activities = append(activities, activity)
	}
	return activities, rows.Err()
}

func (repo *repository) WalkActivities(ctx context.Context, user domain.UserID, maxFieldBytes int, visit func(domain.Activity) error) error {
	if err := validUser(user); err != nil {
		return err
	}
	if maxFieldBytes <= 0 {
		return domain.ErrValidation
	}
	rows, err := repo.tx.QueryContext(ctx, `WITH bounded AS (
		SELECT *, (octet_length(project_name) > ? OR octet_length(activity_name) > ? OR octet_length(project_id) > ? OR octet_length(activity_id) > ?) AS oversized
		FROM activities WHERE user_id = ?)
		SELECT id, CASE WHEN oversized THEN '' ELSE project_name END, CASE WHEN oversized THEN '' ELSE activity_name END,
		CASE WHEN oversized THEN '' ELSE project_id END, CASE WHEN oversized THEN '' ELSE activity_id END, hidden, oversized
		FROM bounded ORDER BY id`, maxFieldBytes, maxFieldBytes, maxFieldBytes, maxFieldBytes, user)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var activity domain.Activity
		var oversized bool
		if err := rows.Scan(&activity.ID, &activity.ProjectName, &activity.ActivityName, &activity.ProjectID, &activity.ActivityID, &activity.Hidden, &oversized); err != nil {
			return err
		}
		if oversized {
			return fmt.Errorf("%w: activity field size limit exceeded", domain.ErrValidation)
		}
		if err := visit(activity); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (repo *repository) GetActivity(ctx context.Context, user domain.UserID, id int64) (domain.Activity, error) {
	if err := validUser(user); err != nil {
		return domain.Activity{}, err
	}
	activity, err := scanActivity(repo.tx.QueryRowContext(ctx, "SELECT id, project_name, activity_name, project_id, activity_id, hidden FROM activities WHERE user_id = ? AND id = ?", user, id))
	if errors.Is(err, sql.ErrNoRows) {
		return activity, repo.missing(ctx, "activities", user, id)
	}
	return activity, err
}

func (repo *repository) CreateActivity(ctx context.Context, user domain.UserID, activity domain.Activity) (domain.Activity, error) {
	if err := repo.writable(user); err != nil {
		return domain.Activity{}, err
	}
	result, err := repo.tx.ExecContext(ctx, "INSERT INTO activities(user_id, project_name, activity_name, project_id, activity_id, hidden) VALUES (?, ?, ?, ?, ?, ?)", user, activity.ProjectName, activity.ActivityName, activity.ProjectID, activity.ActivityID, activity.Hidden)
	if err != nil {
		return domain.Activity{}, err
	}
	activity.ID, err = result.LastInsertId()
	return activity, err
}

func (repo *repository) UpdateActivity(ctx context.Context, user domain.UserID, activity domain.Activity) (domain.Activity, error) {
	if err := repo.writable(user); err != nil {
		return domain.Activity{}, err
	}
	if _, err := repo.GetActivity(ctx, user, activity.ID); err != nil {
		return domain.Activity{}, err
	}
	_, err := repo.tx.ExecContext(ctx, "UPDATE activities SET project_name=?, activity_name=?, project_id=?, activity_id=?, hidden=? WHERE user_id=? AND id=?", activity.ProjectName, activity.ActivityName, activity.ProjectID, activity.ActivityID, activity.Hidden, user, activity.ID)
	return activity, err
}

func (repo *repository) DeleteActivity(ctx context.Context, user domain.UserID, id int64) error {
	if err := repo.writable(user); err != nil {
		return err
	}
	if _, err := repo.GetActivity(ctx, user, id); err != nil {
		return err
	}
	var referenced bool
	if err := repo.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM bookings WHERE user_id=? AND activity_id=?)", user, id).Scan(&referenced); err != nil {
		return err
	}
	if referenced {
		return domain.ErrConflict
	}
	_, err := repo.tx.ExecContext(ctx, "DELETE FROM activities WHERE user_id=? AND id=?", user, id)
	return err
}

func (repo *repository) ListBookings(ctx context.Context, user domain.UserID, start, end domain.Date) ([]domain.Booking, error) {
	if err := validUser(user); err != nil {
		return nil, err
	}
	if _, err := domain.ParseDate(string(start)); err != nil {
		return nil, err
	}
	if _, err := domain.ParseDate(string(end)); err != nil {
		return nil, err
	}
	return repo.listBookings(ctx, user, " AND day >= ? AND day < ?", start, end)
}

func (repo *repository) ListBookingsOnDay(ctx context.Context, user domain.UserID, day domain.Date) ([]domain.Booking, error) {
	if err := validUser(user); err != nil {
		return nil, err
	}
	if _, err := domain.ParseDate(string(day)); err != nil {
		return nil, err
	}
	return repo.listBookings(ctx, user, " AND day = ?", day)
}

func (repo *repository) ListAllBookings(ctx context.Context, user domain.UserID) ([]domain.Booking, error) {
	if err := validUser(user); err != nil {
		return nil, err
	}
	return repo.listBookings(ctx, user, "")
}

func (repo *repository) WalkBookings(ctx context.Context, user domain.UserID, maxFieldBytes int, visit func(domain.Booking) error) error {
	if err := validUser(user); err != nil {
		return err
	}
	if maxFieldBytes <= 0 {
		return domain.ErrValidation
	}
	rows, err := repo.tx.QueryContext(ctx, `WITH bounded AS (
		SELECT *, (octet_length(day) > ? OR octet_length(comment) > ?) AS oversized
		FROM bookings WHERE user_id = ?)
		SELECT id, CASE WHEN oversized THEN '' ELSE day END, start_minute, end_minute, activity_id,
		CASE WHEN oversized THEN '' ELSE comment END, oversized FROM bounded ORDER BY day, start_minute, id`, maxFieldBytes, maxFieldBytes, user)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var booking domain.Booking
		var end sql.NullInt64
		var oversized bool
		if err := rows.Scan(&booking.ID, &booking.Day, &booking.Start, &end, &booking.ActivityID, &booking.Comment, &oversized); err != nil {
			return err
		}
		if oversized {
			return fmt.Errorf("%w: booking field size limit exceeded", domain.ErrValidation)
		}
		if end.Valid {
			minute := domain.MinuteOfDay(end.Int64)
			booking.End = &minute
		}
		if err := visit(booking); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (repo *repository) listBookings(ctx context.Context, user domain.UserID, filter string, args ...any) ([]domain.Booking, error) {
	args = append([]any{user}, args...)
	rows, err := repo.tx.QueryContext(ctx, "SELECT id, day, start_minute, end_minute, activity_id, comment FROM bookings WHERE user_id = ?"+filter+" ORDER BY day, start_minute, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bookings := make([]domain.Booking, 0)
	for rows.Next() {
		booking, err := scanBooking(rows)
		if err != nil {
			return nil, err
		}
		bookings = append(bookings, booking)
	}
	return bookings, rows.Err()
}

func (repo *repository) GetBooking(ctx context.Context, user domain.UserID, id int64) (domain.Booking, error) {
	if err := validUser(user); err != nil {
		return domain.Booking{}, err
	}
	booking, err := scanBooking(repo.tx.QueryRowContext(ctx, "SELECT id, day, start_minute, end_minute, activity_id, comment FROM bookings WHERE user_id=? AND id=?", user, id))
	if errors.Is(err, sql.ErrNoRows) {
		return booking, repo.missing(ctx, "bookings", user, id)
	}
	return booking, err
}

func (repo *repository) validateBooking(ctx context.Context, user domain.UserID, booking domain.Booking) error {
	if _, err := domain.ParseDate(string(booking.Day)); err != nil {
		return err
	}
	if !booking.Start.ValidStart() || (booking.End != nil && !booking.End.ValidEnd()) {
		return fmt.Errorf("%w: invalid time", domain.ErrValidation)
	}
	var owner string
	err := repo.tx.QueryRowContext(ctx, "SELECT user_id FROM activities WHERE id = ?", booking.ActivityID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != string(user)) {
		return fmt.Errorf("%w: invalid activity reference", domain.ErrValidation)
	}
	return err
}

func (repo *repository) CreateBooking(ctx context.Context, user domain.UserID, booking domain.Booking) (domain.Booking, error) {
	if err := repo.writable(user); err != nil {
		return domain.Booking{}, err
	}
	if err := repo.validateBooking(ctx, user, booking); err != nil {
		return domain.Booking{}, err
	}
	result, err := repo.tx.ExecContext(ctx, "INSERT INTO bookings(user_id, day, start_minute, end_minute, activity_id, comment) VALUES (?, ?, ?, ?, ?, ?)", user, booking.Day, booking.Start, booking.End, booking.ActivityID, booking.Comment)
	if err != nil {
		return domain.Booking{}, err
	}
	booking.ID, err = result.LastInsertId()
	return booking, err
}

func (repo *repository) UpdateBooking(ctx context.Context, user domain.UserID, booking domain.Booking) (domain.Booking, error) {
	if err := repo.writable(user); err != nil {
		return domain.Booking{}, err
	}
	if _, err := repo.GetBooking(ctx, user, booking.ID); err != nil {
		return domain.Booking{}, err
	}
	if err := repo.validateBooking(ctx, user, booking); err != nil {
		return domain.Booking{}, err
	}
	_, err := repo.tx.ExecContext(ctx, "UPDATE bookings SET day=?, start_minute=?, end_minute=?, activity_id=?, comment=? WHERE user_id=? AND id=?", booking.Day, booking.Start, booking.End, booking.ActivityID, booking.Comment, user, booking.ID)
	return booking, err
}

func (repo *repository) DeleteBooking(ctx context.Context, user domain.UserID, id int64) error {
	if err := repo.writable(user); err != nil {
		return err
	}
	if _, err := repo.GetBooking(ctx, user, id); err != nil {
		return err
	}
	_, err := repo.tx.ExecContext(ctx, "DELETE FROM bookings WHERE user_id=? AND id=?", user, id)
	return err
}
