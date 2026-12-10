package schematic_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/ondrej-li/schematic"
)

func ExampleDiff() {
	const spec = `openapi: 3.1.0
info:
  title: Example
  version: 1.0.0
components:
  schemas:
    Account:
      x-db-table: accounts
      type: object
      required: [id, email]
      properties:
        id:
          type: string
          format: uuid
          x-db-pk: true
        email:
          type: string
          x-db-unique: true
`

	plan, err := schematic.Diff(
		context.Background(),
		schematic.FromEmpty(),
		schematic.FromOpenAPIBytes([]byte(spec)),
	)
	if err != nil {
		panic(err)
	}

	sql := schematic.RenderSQL(plan)
	fmt.Println(strings.Contains(sql, `CREATE TABLE "accounts"`))
	// Output:
	// true
}
