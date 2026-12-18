// Package store is the only package that talks to Postgres: the Store interface, its pgx implementation, the in-memory fake in storetest, and the embedded schema migrations.
//
// A migration whose first line is exactly "-- additive" is marked additive only if
// the previous binary reads and writes correctly against the database after it.
package store
