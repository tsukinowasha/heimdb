package backend

import (
	"database/sql"
	"strings"
	"testing"
)

// Stage 134: the network tables (wp_blogs, wp_site, wp_sitemeta, wp_blogmeta, wp_signups, wp_registration_log) and
// subsites created or deleted on a branch. The fixture is stage 133's multisiteFixture (sites 1 and 2).

// The domain and the public flag of a site, and the network's wp_site row, are kept as each side has them: a staging
// branch's domain is neither merged nor overwritten by a sync. Other wp_blogs columns are merged.
func TestNetworkDomainKept(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	for _, q := range []string{
		"UPDATE wp_blogs SET domain = 'staging.example', public = 0, last_updated = '2026-12-01 00:00:00'",
		"UPDATE wp_blogs SET path = '/renamed/', archived = 1 WHERE blog_id = 2",
		"UPDATE wp_site SET domain = 'staging.example'",
	} {
		mustExec(t, staging, q)
	}
	mustExec(t, mainDB, "UPDATE wp_blogs SET last_updated = '2026-12-02 00:00:00' WHERE blog_id = 2")
	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', '*')")
	if len(rowsWith(got, "wp_blogs|blog_id=2|update|none|update||path,archived|")) != 1 || len(rowsWith(got, "wp_blogs|blog_id=1|")) != 0 ||
		len(rowsWith(got, "wp_site|id=1|update|none|skip||")) != 1 {
		t.Errorf("diff:\n%s", strings.Join(got, "\n"))
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for q, want := range map[string]string{
		"SELECT GROUP_CONCAT(domain, public, path, archived, last_updated ORDER BY blog_id) FROM wp_blogs": "prod.example1/00000-00-00 00:00:00,prod.example1/renamed/12026-12-02 00:00:00",
		"SELECT domain FROM wp_site": "prod.example",
	} {
		if got := one(t, mainDB, q); got != want {
			t.Errorf("parent: %s: %q, want %q", q, got, want)
		}
	}
	mustExec(t, mainDB, "UPDATE wp_blogs SET mature = 1, last_updated = '2026-12-03 00:00:00' WHERE blog_id = 2")
	mustExec(t, mainDB, "UPDATE wp_site SET path = '/'")
	got = diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, "wp_blogs|synced|0|1|0|")) != 1 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
	for q, want := range map[string]string{
		"SELECT GROUP_CONCAT(domain, public, mature ORDER BY blog_id) FROM wp_blogs": "staging.example00,staging.example01",
		"SELECT domain FROM wp_site": "staging.example",
	} {
		if got := one(t, staging, q); got != want {
			t.Errorf("branch: %s: %q, want %q", q, got, want)
		}
	}
}

// Network options are matched by site_id and meta_key: the same option added on both sides is a conflict, not a
// duplicate. Counts, versions and siteurl are skipped; a key with more than one row on a side is not merged; merging
// super admins who are not users on the parent gives a warning.
func TestNetworkSitemeta(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	for _, q := range []string{
		"UPDATE wp_sitemeta SET meta_value = 'Net staged' WHERE meta_key = 'site_name'",
		"UPDATE wp_sitemeta SET meta_value = '3' WHERE meta_key = 'blog_count'",
		"UPDATE wp_sitemeta SET meta_value = 'http://staging.example/' WHERE meta_key = 'siteurl'",
		`UPDATE wp_sitemeta SET meta_value = 'a:2:{i:0;s:5:"admin";i:1;s:5:"ghost";}' WHERE meta_key = 'site_admins'`,
		"INSERT INTO wp_sitemeta (site_id, meta_key, meta_value) VALUES (1, 'both', 'staging'), (1, 'dup', 'a'), (1, 'dup', 'b'), (1, '_site_transient_x', 'y')",
	} {
		mustExec(t, staging, q)
	}
	mustExec(t, mainDB, "INSERT INTO wp_sitemeta (site_id, meta_key, meta_value) VALUES (1, 'both', 'prod')")
	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', 'wp_sitemeta')")
	for _, want := range []string{
		"wp_sitemeta|site_id=1,meta_key=site_name|update|none|update||meta_value|",
		"wp_sitemeta|site_id=1,meta_key=blog_count|update|none|skip||",
		"wp_sitemeta|site_id=1,meta_key=siteurl|update|none|skip||",
		"wp_sitemeta|site_id=1,meta_key=_site_transient_x|insert|none|skip||",
		"wp_sitemeta|site_id=1,meta_key=dup|insert|none|skip|||more than one row has this key",
		"wp_sitemeta|site_id=1,meta_key=both|insert|insert|conflict||meta_value|",
		"wp_sitemeta|site_id=1,meta_key=site_admins|update|none|update||meta_value|",
		"wp_sitemeta|site_id=1,meta_key=site_admins|||warning|||names logins the parent does not have (ghost)",
	} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	mustExec(t, mainDB, "CALL heimdb_branch_resolve('staging', 'wp_sitemeta', 'site_id=1,meta_key=both', 'parent')")
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	if got := one(t, mainDB, "SELECT GROUP_CONCAT(meta_key, '=', meta_value ORDER BY meta_key) FROM wp_sitemeta WHERE meta_key IN ('site_name', 'blog_count', 'siteurl', 'both', 'dup')"); got != "blog_count=2,both=prod,site_name=Net staged,siteurl=http://prod.example/" {
		t.Errorf("parent: %s", got)
	}
	mustExec(t, mainDB, "UPDATE wp_sitemeta SET meta_value = '5' WHERE meta_key = 'blog_count'")
	mustExec(t, mainDB, "UPDATE wp_sitemeta SET meta_value = 'Net prod' WHERE meta_key = 'site_name'")
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if got := one(t, staging, "SELECT GROUP_CONCAT(meta_key, '=', meta_value ORDER BY meta_key) FROM wp_sitemeta WHERE meta_key IN ('site_name', 'blog_count', 'siteurl')"); got != "blog_count=3,site_name=Net prod,siteurl=http://staging.example/" {
		t.Errorf("branch: %s", got)
	}
}

// Site meta skips the database version; sign-ups and the registration log are parent-only.
func TestNetworkBlogmetaAndSignups(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	for _, q := range []string{
		"INSERT INTO wp_blogmeta (blog_id, meta_key, meta_value) VALUES (2, 'db_version', '60717'), (2, 'note', 'x')",
		"INSERT INTO wp_signups (domain, path, title, user_login, user_email, activation_key, meta) VALUES ('', '', '', 'u', 'u@example.com', 'k', '')",
		"INSERT INTO wp_registration_log (email, IP, blog_id) VALUES ('u@example.com', '127.0.0.1', 2)",
	} {
		mustExec(t, staging, q)
	}
	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', '*')")
	for _, want := range []string{
		"wp_blogmeta|meta_id=10000000000|insert|none|skip|||database version of the site",
		"wp_blogmeta|meta_id=10000000001|insert|none|insert||",
		"wp_signups|signup_id=10000000000|insert|none|skip|||branch changes to this table are not merged",
		"wp_registration_log|ID=10000000000|insert|none|skip|||branch changes to this table are not merged",
	} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	if got := one(t, mainDB, "SELECT CONCAT((SELECT GROUP_CONCAT(meta_key) FROM wp_blogmeta), '/', (SELECT COUNT(*) FROM wp_signups), '/', (SELECT COUNT(*) FROM wp_registration_log))"); got != "note/0/0" {
		t.Errorf("parent: %s", got)
	}
	mustExec(t, mainDB, "INSERT INTO wp_signups (domain, path, title, user_login, user_email, activation_key, meta) VALUES ('', '', '', 'p', 'p@example.com', 'k2', '')")
	got = diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, "wp_signups|not synced|0|0|0|0|0|0|0|network tables kept as the branch has them")) != 1 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
}

// A subsite created on the branch is not merged: its wp_blogs row, its blog tables, a plugin's table with its prefix
// and its site meta. Other changes in the same merge are applied, and a main-site table whose name starts with digits
// is merged as an ordinary new table.
func TestSubsiteCreatedOnBranch(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, staging, "INSERT INTO wp_blogs (site_id, domain, path) VALUES (1, 'staging.example', '/new/')")
	id := one(t, staging, "SELECT MAX(blog_id) FROM wp_blogs")
	prefix := "wp_" + id + "_"
	createSubsite(t, staging, prefix)
	for _, q := range []string{
		"CREATE TABLE " + prefix + "foo (id int PRIMARY KEY)",
		"INSERT INTO " + prefix + "foo VALUES (1)",
		"INSERT INTO wp_blogmeta (blog_id, meta_key, meta_value) VALUES (" + id + ", 'note', 'x')",
		"CREATE TABLE wp_2023_log (id int PRIMARY KEY)",
		"UPDATE wp_2_options SET option_value = 'Sub staged' WHERE option_name = 'blogname'",
	} {
		mustExec(t, staging, q)
	}
	reason := "subsite created on the branch: create subsites on production, then sync"
	got := diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for _, want := range []string{
		prefix + "options|subsite not merged|0|0|0|0|0|0|0|" + reason,
		prefix + "posts|subsite not merged|0|0|0|0|0|0|0|" + reason,
		prefix + "foo|subsite not merged|0|0|0|0|0|0|0|" + reason,
		"wp_blogs|merged|0|0|0|1|",
		"wp_blogmeta|merged|0|0|0|1|",
		"wp_2023_log|merged|",
		"wp_2_options|merged|0|1|0|",
	} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	for q, want := range map[string]string{
		"SELECT COUNT(*) FROM wp_blogs":                                        "2",
		"SELECT COUNT(*) FROM wp_blogmeta":                                     "0",
		"SHOW TABLES LIKE '" + prefix + "%'":                                   "",
		"SHOW TABLES LIKE 'wp\\_2023\\_log'":                                   "wp_2023_log",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'blogname'": "Sub staged",
	} {
		if got := oneOrEmpty(t, mainDB, q); got != want {
			t.Errorf("parent: %s: %q, want %q", q, got, want)
		}
	}
	// A sync keeps it on the branch.
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if got := one(t, staging, "SELECT COUNT(*) FROM "+prefix+"options"); got != "5" {
		t.Errorf("branch's new subsite after a sync: %s options", got)
	}
}

// A subsite deleted on the branch is not deleted on the parent: its wp_blogs row and site meta stay, as do its tables.
func TestSubsiteDeletedOnBranch(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, mainDB, "INSERT INTO wp_blogmeta (blog_id, meta_key, meta_value) VALUES (2, 'note', 'x')")
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
	mustExec(t, staging, "DELETE FROM wp_blogs WHERE blog_id = 2")
	mustExec(t, staging, "DELETE FROM wp_blogmeta WHERE blog_id = 2")
	for _, name := range subsiteTables {
		mustExec(t, staging, "DROP TABLE wp_2_"+name)
	}
	reason := "subsite deleted on the branch: delete subsites on production"
	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', '*')")
	for _, want := range []string{
		"wp_blogs|blog_id=2|delete|none|skip|||" + reason,
		"wp_blogmeta|meta_id=1|delete|none|skip|||" + reason,
	} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	if got := one(t, mainDB, "SELECT CONCAT((SELECT COUNT(*) FROM wp_blogs), '/', (SELECT COUNT(*) FROM wp_blogmeta), '/', (SELECT COUNT(*) FROM wp_2_options))"); got != "2/1/5" {
		t.Errorf("parent: %s", got)
	}
}

// A subsite deleted on production: a sync removes its wp_blogs row from the branch but leaves its tables, and the next
// merge does not create them on production again. A subsite created on production is synced with a warning.
func TestSubsiteDeletedOnParentThenSync(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, mainDB, "DELETE FROM wp_blogs WHERE blog_id = 2")
	for _, name := range subsiteTables {
		mustExec(t, mainDB, "DROP TABLE wp_2_"+name)
	}
	mustExec(t, mainDB, "INSERT INTO wp_blogs (blog_id, site_id, domain, path) VALUES (3, 1, 'prod.example', '/s3/')")
	createSubsite(t, mainDB, "wp_3_")
	got := diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, "wp_blogs|synced|1|0|1|0|0|0|1|blog_id=3: subsite created on the parent; rewrite its domain")) != 1 ||
		len(rowsWith(got, "wp_3_options|new table|")) != 1 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
	if got := one(t, staging, "SELECT COUNT(*) FROM wp_2_options"); got != "5" {
		t.Fatalf("the branch's wp_2_options after the sync: %s", got)
	}
	mustExec(t, staging, "UPDATE wp_2_options SET option_value = 'Sub staged' WHERE option_name = 'blogname'")
	got = diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')")
	if len(rowsWith(got, "wp_2_options|subsite not merged|0|0|0|0|0|0|0|subsite is not on the parent")) != 1 {
		t.Errorf("merge:\n%s", strings.Join(got, "\n"))
	}
	if got := oneOrEmpty(t, mainDB, "SHOW TABLES LIKE 'wp\\_2\\_%'"); got != "" {
		t.Errorf("the parent has %s again", got)
	}
}

// oneOrEmpty is one, but returns "" when the query returns no rows.
func oneOrEmpty(t *testing.T, db *sql.DB, q string) string {
	t.Helper()
	var v sql.NullString
	err := db.QueryRow(q).Scan(&v)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v.String
}

// After a merge, a sync does not copy back the tables of a subsite deleted on the branch (the merge left them on
// production), and does not list the tables of a subsite created on the branch.
func TestSubsiteSyncAfterMerge(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, staging, "DELETE FROM wp_blogs WHERE blog_id = 2")
	for _, name := range subsiteTables {
		mustExec(t, staging, "DROP TABLE wp_2_"+name)
	}
	mustExec(t, staging, "INSERT INTO wp_blogs (site_id, domain, path) VALUES (1, 'staging.example', '/new/')")
	prefix := "wp_" + one(t, staging, "SELECT MAX(blog_id) FROM wp_blogs") + "_"
	createSubsite(t, staging, prefix)
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	got := diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, "wp_2_options|subsite not synced|0|0|0|0|0|0|0|subsite deleted on the branch")) != 1 || len(rowsWith(got, prefix)) != 0 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
	if got := oneOrEmpty(t, staging, "SHOW TABLES LIKE 'wp\\_2\\_%'"); got != "" {
		t.Errorf("the branch has %s again", got)
	}
	if got := one(t, staging, "SELECT COUNT(*) FROM "+prefix+"options"); got != "5" {
		t.Errorf("the branch's new subsite: %s options", got)
	}
}

// A subsite created on the branch stays out of later merges too: a plugin table created on it after the first merge is
// not created on the parent, and its tables are listed as not merged rather than dropped on the parent.
func TestSubsiteCreatedOnBranchTwoMerges(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, staging, "INSERT INTO wp_blogs (site_id, domain, path) VALUES (1, 'staging.example', '/new/')")
	prefix := "wp_" + one(t, staging, "SELECT MAX(blog_id) FROM wp_blogs") + "_"
	createSubsite(t, staging, prefix)
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	mustExec(t, staging, "CREATE TABLE "+prefix+"bar (id int PRIMARY KEY)")
	reason := "subsite created on the branch: create subsites on production, then sync"
	got := diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for _, want := range []string{prefix + "bar|subsite not merged|0|0|0|0|0|0|0|" + reason, prefix + "options|subsite not merged|0|0|0|0|0|0|0|" + reason} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	if got := oneOrEmpty(t, mainDB, "SHOW TABLES LIKE '"+strings.ReplaceAll(prefix, "_", "\\_")+"%'"); got != "" {
		t.Errorf("the parent has %s", got)
	}
}

// A subsite deleted on production: after a sync, neither its blog tables nor a plugin's table with its prefix are
// created on production again by a merge, and the sync lists the tables it leaves on the branch.
func TestSubsiteDeletedOnParentPluginTable(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, mainDB, "CREATE TABLE wp_2_foo (id int PRIMARY KEY)")
	mustExec(t, mainDB, "INSERT INTO wp_2_foo VALUES (1)")
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
	mustExec(t, mainDB, "DELETE FROM wp_blogs WHERE blog_id = 2")
	for _, name := range append(subsiteTables, "foo") {
		mustExec(t, mainDB, "DROP TABLE wp_2_"+name)
	}
	got := diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, "wp_2_foo|dropped on parent (not synced)|")) != 1 || len(rowsWith(got, "wp_2_options|dropped on parent (not synced)|")) != 1 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
	mustExec(t, staging, "INSERT INTO wp_2_foo VALUES (2)")
	got = diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')")
	if len(rowsWith(got, "wp_2_foo|subsite not merged|0|0|0|0|0|0|0|subsite is not on the parent")) != 1 {
		t.Errorf("merge:\n%s", strings.Join(got, "\n"))
	}
	if got := oneOrEmpty(t, mainDB, "SHOW TABLES LIKE 'wp\\_2\\_%'"); got != "" {
		t.Errorf("the parent has %s again", got)
	}
}

// After a merge, a sync does not bring back the wp_blogs and wp_blogmeta rows of a subsite the branch deleted, even
// when production changed them.
func TestSubsiteDeletedOnBranchSyncRows(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, staging, "DELETE FROM wp_blogs WHERE blog_id = 2")
	for _, name := range subsiteTables {
		mustExec(t, staging, "DROP TABLE wp_2_"+name)
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	mustExec(t, mainDB, "UPDATE wp_blogs SET last_updated = '2026-12-03 00:00:00', mature = 1 WHERE blog_id = 2")
	mustExec(t, mainDB, "INSERT INTO wp_blogmeta (blog_id, meta_key, meta_value) VALUES (2, 'note', 'x')")
	got := diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, "subsite created on the parent")) != 0 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
	if got := one(t, staging, "SELECT CONCAT((SELECT GROUP_CONCAT(blog_id) FROM wp_blogs), '/', (SELECT COUNT(*) FROM wp_blogmeta))"); got != "1/0" {
		t.Errorf("branch: %s", got)
	}
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if got := one(t, staging, "SELECT GROUP_CONCAT(blog_id) FROM wp_blogs"); got != "1" {
		t.Errorf("branch after a second sync: %s", got)
	}
}
