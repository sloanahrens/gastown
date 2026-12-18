// Package store is the only package that talks to Postgres: the Store interface, its pgx implementation, the in-memory fake in storetest, and the embedded schema migrations.
//
// Marker rule: a migration is marked additive only if the previous binary reads and
// writes correctly against the database after it. Its first line is "-- additive"
// (trailing spaces and a CR ignored), and the runner records the mark in
// tracker.schema_migrations.additive.
package store
