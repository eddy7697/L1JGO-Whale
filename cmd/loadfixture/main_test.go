package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFixtureConservationPostgres(t *testing.T) {
	if os.Getenv("L1JGO_LOAD_DSN") == "" {
		t.Skip("requires a new disposable l1jload_ database")
	}
	t.Setenv("TESTBOT_PASSWORD", "fixture-test-password")
	o := options{mode: "seed", prefix: "load", clients: 2, slots: 32, runtime: filepath.Join(t.TempDir(), "runtime")}
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	if err := run(o); err == nil {
		t.Fatal("reseed of nonempty database accepted")
	}
	o.mode = "verify"
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("L1JGO_LOAD_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Account for a genuine withdrawal charge, then detect an extra unit of currency.
	if _, err = pool.Exec(ctx, `UPDATE character_items SET count=count-30 WHERE char_id=10000 AND item_id=40308`); err != nil {
		t.Fatal(err)
	}
	o.withdrawals = 1
	if err = run(o); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE character_items SET count=count+1 WHERE char_id=10000 AND item_id=40308`); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err == nil {
		t.Fatal("minted currency was not detected")
	}
	if _, err = pool.Exec(ctx, `UPDATE character_items SET count=count-1 WHERE char_id=10000 AND item_id=40308; UPDATE character_items SET obj_id=1000000 WHERE char_id=10001 AND item_id=40308`); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err == nil {
		t.Fatal("duplicate object identity was not detected")
	}
	if _, err = pool.Exec(ctx, `UPDATE character_items SET obj_id=1000100 WHERE char_id=10001 AND item_id=40308; UPDATE accounts SET online=true WHERE name='load000'`); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err == nil {
		t.Fatal("account still saving was not detected")
	}
	if _, err = pool.Exec(ctx, `UPDATE accounts SET online=false; INSERT INTO economic_wal(tx_type,from_char,to_char,item_id,count) VALUES ('trade',10000,10001,40010,1)`); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err == nil {
		t.Fatal("uncheckpointed WAL was not detected")
	}
	if _, err = pool.Exec(ctx, `UPDATE economic_wal SET processed=true; UPDATE character_items SET count=count-1 WHERE char_id=10000 AND item_id=40010; INSERT INTO warehouse_items(account_name,char_name,item_id,count,item_obj_id) VALUES ('load000','load000',40010,1,1999999)`); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE warehouse_items SET account_name='foreign'`); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err == nil {
		t.Fatal("foreign warehouse ownership was not detected")
	}
}

func TestServerConfigIsolation(t *testing.T) {
	dsn := "postgres://fixture:password@127.0.0.1:5454/l1jload_config?sslmode=disable"
	t.Setenv("L1JGO_LOAD_DSN", dsn)
	path := filepath.Join(t.TempDir(), "server.toml")
	good := fmt.Sprintf("[database]\ndsn=%q\n[network]\nbind_address=%q\n[server]\nmax_online_users=12\n[character]\nauto_create_accounts=false\n", dsn, "127.0.0.1:5455")
	if err := os.WriteFile(path, []byte(good), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkConfig(path, 12); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"[database]\ndsn=\"sslmode=disable\"\n",
		fmt.Sprintf("[database]\ndsn=%q\n[network]\nbind_address=\"0.0.0.0:7001\"\n", dsn),
		fmt.Sprintf("[wrong_section]\ndsn=%q\n[network]\nbind_address=\"127.0.0.1:5455\"\n", dsn),
	} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := checkConfig(path, 12); err == nil {
			t.Fatal("accepted configuration outside isolated target")
		}
	}
}

func TestDSNIsolation(t *testing.T) {
	for _, dsn := range []string{"", "sslmode=disable", "postgres://localhost:5432/l1jload_test", "postgres://127.0.0.1:5432/production", "postgres://192.0.2.1:5432/l1jload_test", "postgres://127.0.0.1:5432/l1jload_test?host=production", "postgres://127.0.0.1:5432/l1jload_test?dbname=production"} {
		if validateDSN(dsn) == nil {
			t.Errorf("accepted unsafe target %q", dsn)
		}
	}
	for _, dsn := range []string{"postgres://fixture:password@127.0.0.1:5454/l1jload_test?sslmode=disable", "postgres://[::1]:5454/l1jload_test"} {
		if err := validateDSN(dsn); err != nil {
			t.Fatal(err)
		}
	}
}
