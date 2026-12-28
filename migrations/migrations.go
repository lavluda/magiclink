// Package migrations makes the magic_links table of cesargb/laravel-magiclink. Do
// not run it on a database where the PHP package made the table.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// All holds the migrations of the package.
var All = []db.Migration{{Name: "2017_07_06_000000_create_table_magic_links", Run: createMagicLinks}}

func createMagicLinks(ctx context.Context) error {
	return schema.Create(ctx, "magic_links", func(table *schema.Blueprint) {
		table.UUID("id").Primary()
		table.String("token")
		table.Text("action")
		table.TinyInteger("num_visits").Unsigned().Default(0)
		table.TinyInteger("max_visits").Unsigned().Nullable()
		table.Timestamp("available_at").Nullable()
		table.Timestamps()
		table.String("access_code").Nullable()
		table.Index("available_at")
		table.Index("max_visits", "num_visits")
	})
}
