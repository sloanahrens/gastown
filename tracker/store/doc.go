// Package store is the only package that talks to Postgres: the Store interface, its pgx implementation, the in-memory fake in storetest, and the embedded schema migrations.
//
// Marker rule: a migration is marked additive only if the previous binary reads and
// writes correctly against the database after it. Its first line is "-- additive"
// (trailing spaces and a CR ignored), and the runner records the mark in
// tracker.schema_migrations.additive.
//
// The mark also promises that the previous level's requests and answers keep
// their meaning against the new schema, so trackerd serves a client behind it
// (see MinClientLevel). A migration without the mark still refuses those
// clients on purpose.
package store
