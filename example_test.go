package cask_test

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing/fstest"
	"time"

	"github.com/luminyra/cask"
	_ "modernc.org/sqlite"
)

type user struct {
	ID   int `db:",pk"`
	Name string
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func examplePool() *sql.DB {
	pool, err := sql.Open("sqlite", ":memory:")
	must(err)
	pool.SetMaxOpenConns(1)
	return pool
}

func exampleUsers() (*cask.DB, *cask.Table[user], func()) {
	pool := examplePool()
	db, err := cask.New(pool, cask.Config{Dialect: cask.SQLite})
	must(err)
	_, err = db.Exec(context.Background(),
		"CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT UNIQUE); INSERT INTO users VALUES (1, 'Ada'), (2, 'Grace')")
	must(err)
	return db, db.Table[user]("users"), func() { must(pool.Close()) }
}

func ExampleNew() {
	pool := examplePool()
	defer pool.Close()
	db, err := cask.New(pool, cask.Config{Dialect: cask.SQLite})
	must(err)
	fmt.Println(db.Dialect().Name())
	// Output: sqlite
}

func ExampleDB_Pool() {
	db, _, closePool := exampleUsers()
	defer closePool()
	fmt.Println(db.Pool().Stats().MaxOpenConnections)
	// Output: 1
}

func ExampleDB_Dialect() {
	db, _, closePool := exampleUsers()
	defer closePool()
	fmt.Println(db.Dialect().Name())
	// Output: sqlite
}

func ExampleDB_Ping() {
	db, _, closePool := exampleUsers()
	defer closePool()
	fmt.Println(db.Ping(context.Background()) == nil)
	// Output: true
}

func ExampleDB_OnReplica() {
	db, _, closePool := exampleUsers()
	defer closePool()
	ctx := db.OnReplica(context.Background())
	count, err := db.Get[int](ctx, "SELECT COUNT(*) FROM users")
	must(err)
	_, err = db.Exec(ctx, "DELETE FROM users")
	fmt.Println(count, errors.Is(err, cask.ErrReadOnly))
	// Output: 2 true
}

func ExampleDB_Get() {
	db, _, closePool := exampleUsers()
	defer closePool()
	got, err := db.Get[user](context.Background(), "SELECT id, name FROM users WHERE id = @id", cask.Args{"id": 1})
	must(err)
	fmt.Println(got.Name)
	// Output: Ada
}

func ExampleDB_List() {
	db, _, closePool := exampleUsers()
	defer closePool()
	names, err := db.List[string](context.Background(), "SELECT name FROM users WHERE id IN (@ids) ORDER BY id", cask.Args{"ids": []int{1, 2}})
	must(err)
	fmt.Println(names)
	// Output: [Ada Grace]
}

func ExampleDB_All() {
	db, _, closePool := exampleUsers()
	defer closePool()
	for name, err := range db.All[string](context.Background(), "SELECT name FROM users ORDER BY id") {
		must(err)
		fmt.Println(name)
	}
	// Output:
	// Ada
	// Grace
}

func ExampleDB_Exec() {
	db, _, closePool := exampleUsers()
	defer closePool()
	result, err := db.Exec(context.Background(), "DELETE FROM users WHERE id = @id", sql.Named("id", 1))
	must(err)
	n, err := result.RowsAffected()
	must(err)
	fmt.Println(n)
	// Output: 1
}

func ExampleDB_Tx() {
	db, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(db.Tx(ctx, func(ctx context.Context) error {
		return users.Insert(ctx, &user{3, "Edsger"})
	}))
	count, err := users.Count(ctx, nil)
	must(err)
	fmt.Println(count)
	// Output: 3
}

func ExampleDB_TxWith() {
	db, _, closePool := exampleUsers()
	defer closePool()
	must(db.TxWith(context.Background(), sql.TxOptions{ReadOnly: true}, func(ctx context.Context) error {
		count, err := db.Get[int](ctx, "SELECT COUNT(*) FROM users")
		fmt.Println(count)
		return err
	}))
	// Output: 2
}

func ExampleDB_TxOf() {
	db, _, closePool := exampleUsers()
	defer closePool()
	must(db.Tx(context.Background(), func(ctx context.Context) error {
		fmt.Println(db.TxOf(ctx) != nil)
		return nil
	}))
	// Output: true
}

func ExampleDB_Conn() {
	db, _, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	q := db.Conn(ctx)
	var name string
	must(q.QueryRowContext(ctx, "SELECT name FROM users WHERE id = ?", 1).Scan(&name))
	fmt.Println(name)
	// Output: Ada
}

func ExampleDB_AfterCommit() {
	db, users, closePool := exampleUsers()
	defer closePool()
	must(db.Tx(context.Background(), func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { fmt.Println("committed") })
		return users.Insert(ctx, &user{3, "Edsger"})
	}))
	// Output: committed
}

func ExampleDB_Table() {
	db, _, closePool := exampleUsers()
	defer closePool()
	users := db.Table[user]("users")
	fmt.Println(users.Name())
	// Output: users
}

func ExampleTable_Name() {
	_, users, closePool := exampleUsers()
	defer closePool()
	fmt.Println(users.Name())
	// Output: users
}

func ExampleTable_Insert() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.Insert(ctx, &user{3, "Edsger"}))
	got, err := users.Get(ctx, 3)
	must(err)
	fmt.Println(got.Name)
	// Output: Edsger
}

func ExampleTable_InsertAll() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.InsertAll(ctx, []user{{3, "Edsger"}, {4, "Linus"}}))
	count, err := users.Count(ctx, nil)
	must(err)
	fmt.Println(count)
	// Output: 4
}

func ExampleTable_Upsert() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.Upsert(ctx, &user{1, "Ada Lovelace"}))
	got, err := users.Get(ctx, 1)
	must(err)
	fmt.Println(got.Name)
	// Output: Ada Lovelace
}

func ExampleTable_UpsertAll() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.UpsertAll(ctx, []user{{1, "Ada Lovelace"}, {3, "Edsger"}}))
	count, err := users.Count(ctx, nil)
	must(err)
	fmt.Println(count)
	// Output: 3
}

func ExampleTable_Get() {
	_, users, closePool := exampleUsers()
	defer closePool()
	got, err := users.Get(context.Background(), 1)
	must(err)
	fmt.Println(got.Name)
	// Output: Ada
}

func ExampleTable_Update() {
	_, users, closePool := exampleUsers()
	defer closePool()
	got := user{1, "Ada Lovelace"}
	must(users.Update(context.Background(), &got, &got.Name))
	fmt.Println(got.Name)
	// Output: Ada Lovelace
}

func ExampleTable_Delete() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.Delete(ctx, 1))
	_, err := users.Get(ctx, 1)
	fmt.Println(errors.Is(err, cask.ErrNotFound))
	// Output: true
}

func ExampleTable_Find() {
	_, users, closePool := exampleUsers()
	defer closePool()
	got, err := users.Find(context.Background(), struct{ Name string }{"Ada"})
	must(err)
	fmt.Println(got)
	// Output: [{1 Ada}]
}

func ExampleTable_Find_args() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	picked, err := users.Find(ctx, cask.Args{"id": []int{1, 2}})
	must(err)
	none, err := users.Find(ctx, cask.Args{"id": []int{}})
	must(err)
	fmt.Println(picked, none)
	// Output: [{1 Ada} {2 Grace}] []
}

func ExampleTable_Find_omitzero() {
	_, users, closePool := exampleUsers()
	defer closePool()
	type userFilter struct {
		Name string `db:",prefix,omitzero"`
	}
	ctx := context.Background()
	all, err := users.Find(ctx, userFilter{})
	must(err)
	some, err := users.Find(ctx, userFilter{Name: "Gr"})
	must(err)
	fmt.Println(all, some)
	// Output: [{1 Ada} {2 Grace}] [{2 Grace}]
}

func ExampleTable_First() {
	_, users, closePool := exampleUsers()
	defer closePool()
	got, err := users.First(context.Background(), nil, cask.Order("-id", "id"))
	must(err)
	fmt.Println(got.Name)
	// Output: Grace
}

func ExampleTable_All() {
	_, users, closePool := exampleUsers()
	defer closePool()
	for got, err := range users.All(context.Background(), nil) {
		must(err)
		fmt.Println(got.Name)
	}
	// Output:
	// Ada
	// Grace
}

func ExampleTable_Page() {
	_, users, closePool := exampleUsers()
	defer closePool()
	page, err := users.Page(context.Background(), nil, cask.Limit(1))
	must(err)
	fmt.Println(page.Items[0].Name, page.Next != "")
	// Output: Ada true
}

func ExampleTable_Count() {
	_, users, closePool := exampleUsers()
	defer closePool()
	got, err := users.Count(context.Background(), nil)
	must(err)
	fmt.Println(got)
	// Output: 2
}

func ExampleTable_Exists() {
	_, users, closePool := exampleUsers()
	defer closePool()
	found, err := users.Exists(context.Background(), struct{ Name string }{"Ada"})
	must(err)
	fmt.Println(found)
	// Output: true
}

func ExampleTable_UpdateWhere() {
	_, users, closePool := exampleUsers()
	defer closePool()
	changed, err := users.UpdateWhere(context.Background(), struct{ Name string }{"Ada"}, cask.Args{"name": "Ada Lovelace"})
	must(err)
	fmt.Println(changed)
	// Output: 1
}

func ExampleTable_DeleteWhere() {
	_, users, closePool := exampleUsers()
	defer closePool()
	deleted, err := users.DeleteWhere(context.Background(), struct{ Name string }{"Ada"})
	must(err)
	fmt.Println(deleted)
	// Output: 1
}

func ExampleOrder() {
	_, users, closePool := exampleUsers()
	defer closePool()
	sort := "" // From the request, such as ?sort=-name.
	got, err := users.Find(context.Background(), nil, cask.Order(cmp.Or(sort, "-name"), "id", "name"))
	must(err)
	fmt.Println(got)
	// Output: [{2 Grace} {1 Ada}]
}

func ExampleSorts() {
	db, _, closePool := exampleUsers()
	defer closePool()
	// Declared once: the API's sort keys and the SQL each one sorts by.
	userSorts := cask.Sorts{"name": "u.name", "name_length": "LENGTH(u.name)"}
	sort := "-name_length" // From the request.
	names, err := db.List[string](context.Background(), "SELECT u.name FROM users u ORDER BY @order",
		cask.Args{"order": userSorts.Order(cmp.Or(sort, "name"))})
	must(err)
	fmt.Println(names)
	// Output: [Grace Ada]
}

func ExampleOrdering_Err() {
	order := cask.Order("email", "name") // From the request: ?sort=email.
	fmt.Println(errors.Is(order.Err(), cask.ErrBadOrder))
	// Output: true
}

func ExampleLimit() {
	_, users, closePool := exampleUsers()
	defer closePool()
	rows, err := users.Find(context.Background(), nil, cask.Limit(1))
	must(err)
	fmt.Println(rows)
	// Output: [{1 Ada}]
}

func ExampleOffset() {
	_, users, closePool := exampleUsers()
	defer closePool()
	rows, err := users.Find(context.Background(), nil, cask.Limit(1), cask.Offset(1))
	must(err)
	fmt.Println(rows)
	// Output: [{2 Grace}]
}

func ExampleAfter() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	cursor := "" // The first request has no cursor.
	for {
		page, err := users.Page(ctx, nil, cask.Limit(1), cask.After(cursor))
		must(err)
		fmt.Println(page.Items[0].Name)
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	// Output:
	// Ada
	// Grace
}

func ExampleForUpdate() {
	db, users, closePool := exampleUsers()
	defer closePool()
	must(db.Tx(context.Background(), func(ctx context.Context) error {
		// SQLite ignores the lock clause.
		row, err := users.First(ctx, nil, cask.ForUpdate())
		fmt.Println(row.Name)
		return err
	}))
	// Output: Ada
}

func ExampleSkipLocked() {
	db, users, closePool := exampleUsers()
	defer closePool()
	must(db.Tx(context.Background(), func(ctx context.Context) error {
		// PostgreSQL and MySQL skip rows locked by other transactions.
		rows, err := users.Find(ctx, nil, cask.SkipLocked())
		fmt.Println(len(rows))
		return err
	}))
	// Output: 2
}

func ExampleOnConflict() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.Upsert(ctx, &user{99, "Ada"}, cask.OnConflict("name"), cask.DoNothing()))
	n, err := users.Count(ctx, nil)
	must(err)
	fmt.Println(n)
	// Output: 2
}

func ExampleSet() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.Upsert(ctx, &user{1, "Ada Lovelace"}, cask.Set("name")))
	got, err := users.Get(ctx, 1)
	must(err)
	fmt.Println(got.Name)
	// Output: Ada Lovelace
}

func ExampleDoNothing() {
	_, users, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	must(users.Upsert(ctx, &user{1, "Changed"}, cask.DoNothing()))
	got, err := users.Get(ctx, 1)
	must(err)
	fmt.Println(got.Name)
	// Output: Ada
}

func ExampleWhere() {
	db, _, closePool := exampleUsers()
	defer closePool()
	filter := struct {
		Suffix string `db:"name,suffix"`
	}{"ce"}
	got, err := db.Get[string](context.Background(), "SELECT name FROM users WHERE @filter", cask.Args{"filter": cask.Where(filter)})
	must(err)
	fmt.Println(got)
	// Output: Grace
}

func ExampleJSON_Value() {
	value := cask.JSON[[]string]{V: []string{"reader"}}
	encoded, err := value.Value()
	must(err)
	fmt.Println(encoded)
	// Output: ["reader"]
}

func ExampleJSON_Scan() {
	var value cask.JSON[[]string]
	must(value.Scan(`["reader"]`))
	fmt.Println(value.V)
	// Output: [reader]
}

func ExampleDB_Migrate() {
	db, _, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	files := fstest.MapFS{"001_accounts.sql": {Data: []byte("CREATE TABLE accounts (id INTEGER PRIMARY KEY);")}}
	must(db.Migrate(ctx, files))
	n, err := db.Get[int](ctx, "SELECT COUNT(*) FROM accounts")
	must(err)
	fmt.Println(n)
	// Output: 0
}

func ExampleMigrations() {
	files := fstest.MapFS{"010_users.sql": {Data: []byte("CREATE TABLE users (id INTEGER PRIMARY KEY);")}}
	list, err := cask.Migrations(files)
	must(err)
	fmt.Println(list[0].Version, list[0].Name)
	// Output: 10 010_users.sql
}

func ExampleMySQL() {
	dialect := cask.MySQL(func(error) cask.Class { return cask.Other })
	fmt.Println(dialect.Name())
	// Output: mysql
}

func ExampleDialect_Name() {
	fmt.Println(cask.Postgres.Name())
	// Output: postgresql
}

func ExampleTime() {
	db, _, closePool := exampleUsers()
	defer closePool()
	ctx := context.Background()
	_, err := db.Exec(ctx, "CREATE TABLE jobs (id TEXT PRIMARY KEY, due INTEGER NOT NULL, done INTEGER)")
	must(err)
	type job struct {
		ID        string
		Due, Done cask.Time
	}
	due := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	_, err = db.Exec(ctx, "INSERT INTO jobs (id, due, done) VALUES (@id, @due, @done)", job{ID: "backup", Due: cask.Time{Time: due}})
	must(err)
	jobs, err := db.List[job](ctx, "SELECT id, due, done FROM jobs WHERE due <= @now", cask.Args{"now": cask.Time{Time: due}})
	must(err)
	fmt.Println(jobs[0].ID, jobs[0].Due.Format(time.DateTime), jobs[0].Done.IsZero())
	// Output: backup 2026-12-23 09:30:00 true
}

func ExampleSplitName() {
	schema, base, err := cask.SplitName("ops.jobs", 55)
	must(err)
	fmt.Println(schema, base)
	_, _, err = cask.SplitName("jobs; DROP TABLE users", 55)
	fmt.Println(errors.Is(err, cask.ErrInvalid))
	// Output:
	// ops jobs
	// true
}
