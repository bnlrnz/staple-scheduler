package main

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func timeDate(t *testing.T, year, month, day int) time.Time {
	t.Helper()
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

func TestGetQuarter(t *testing.T) {
	cases := []struct {
		month int
		want  string
	}{
		{1, "Q1"},
		{3, "Q1"},
		{4, "Q2"},
		{6, "Q2"},
		{7, "Q3"},
		{9, "Q3"},
		{10, "Q4"},
		{12, "Q4"},
	}

	for _, c := range cases {
		got := getQuarter(timeDate(t, 2026, c.month, 15))
		if got != c.want {
			t.Errorf("getQuarter(month %d) = %q, want %q", c.month, got, c.want)
		}
	}
}

func TestGetQuarterBefore(t *testing.T) {
	cases := []struct {
		quarter  string
		year     int
		wantQ    string
		wantYear int
	}{
		{"Q1", 2026, "Q4", 2025},
		{"Q2", 2026, "Q1", 2026},
		{"Q3", 2026, "Q2", 2026},
		{"Q4", 2026, "Q3", 2026},
	}

	for _, c := range cases {
		gotQ, gotYear := getQuarterBefore(c.quarter, c.year)
		if gotQ != c.wantQ || gotYear != c.wantYear {
			t.Errorf("getQuarterBefore(%q, %d) = (%q, %d), want (%q, %d)",
				c.quarter, c.year, gotQ, gotYear, c.wantQ, c.wantYear)
		}
	}
}

func TestShiftEnd(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		x    int
		want []string
	}{
		{"negative index leaves slice unchanged", []string{"a", "b", "c"}, -1, []string{"a", "b", "c"}},
		{"last index leaves slice unchanged", []string{"a", "b", "c"}, 2, []string{"a", "b", "c"}},
		{"index past end leaves slice unchanged", []string{"a", "b", "c"}, 5, []string{"a", "b", "c"}},
		{"first element moves to end", []string{"a", "b", "c"}, 0, []string{"b", "c", "a"}},
		{"middle element moves to end", []string{"a", "b", "c", "d"}, 1, []string{"a", "c", "d", "b"}},
		{"single element is unchanged", []string{"a"}, 0, []string{"a"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := shiftEnd(c.in, c.x)
			if len(got) != len(c.want) {
				t.Fatalf("shiftEnd() returned %d elements, want %d", len(got), len(c.want))
			}
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Fatalf("shiftEnd() = %v, want %v", got, c.want)
				}
			}
		})
	}
}

func TestCheckIfHoliday(t *testing.T) {
	app := &App{
		holidays: map[string]string{
			"2026-12-25": "1. Weihnachtstag",
		},
	}

	isHoliday, name := app.checkIfHoliday(timeDate(t, 2026, 12, 25))
	if !isHoliday || name != "1. Weihnachtstag" {
		t.Errorf("checkIfHoliday(2026-12-25) = (%v, %q), want (true, %q)",
			isHoliday, name, "1. Weihnachtstag")
	}

	isHoliday, name = app.checkIfHoliday(timeDate(t, 2026, 12, 24))
	if isHoliday || name != "" {
		t.Errorf("checkIfHoliday(2026-12-24) = (%v, %q), want (false, %q)",
			isHoliday, name, "")
	}
}

func TestGetGroupIdByName(t *testing.T) {
	groups := []*GroupInfo{
		{ID: "group-1", Name: "Gruppe Nord"},
		{ID: "group-2", Name: "Gruppe Süd"},
	}

	if got := GetGroupIdByName(groups, "Gruppe Süd"); got != "group-2" {
		t.Errorf("GetGroupIdByName() = %q, want %q", got, "group-2")
	}
	if got := GetGroupIdByName(groups, "missing"); got != "" {
		t.Errorf("GetGroupIdByName() = %q, want empty string", got)
	}
}

func TestScheduleQuarterFairUnlocksSkippedSlotWithoutGroup(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE groups (group_id TEXT PRIMARY KEY, group_name TEXT, serves_saturday BOOLEAN, serves_sunday BOOLEAN, serves_holiday BOOLEAN, created_at TIMESTAMP);
		CREATE TABLE service_days (service_day_id TEXT PRIMARY KEY, service_date DATE, day_name TEXT, quarter TEXT, is_special BOOLEAN, special_name TEXT);
		CREATE TABLE service_slots (slot_id TEXT PRIMARY KEY, service_day_id TEXT, skip_slot INTEGER, problems TEXT, slot_type TEXT, slot_name TEXT, assigned_group_id TEXT);
		INSERT INTO groups VALUES ('g1', 'Gruppe A', 1, 1, 1, '2026-01-01');
		INSERT INTO service_days VALUES ('d1', '2026-04-04', 'Saturday', 'Q2', 0, NULL);
		INSERT INTO service_slots VALUES ('s1', 'd1', 1, NULL, 'morning', 'Saturday morning 2026-04-04', NULL);
	`)
	if err != nil {
		t.Fatal(err)
	}

	app := &App{db: db}
	problems, err := app.ScheduleQuarterFair("Q2", 2026, 27, 2)
	if err != nil {
		t.Fatalf("ScheduleQuarterFair() error = %v", err)
	}

	var skip int
	if err := db.QueryRow(`SELECT skip_slot FROM service_slots WHERE slot_id = 's1'`).Scan(&skip); err != nil {
		t.Fatal(err)
	}
	if skip != 0 {
		t.Fatalf("locked slot without a group should be unlocked, skip_slot = %d, problems = %v", skip, problems)
	}
	if len(problems) == 0 {
		t.Fatal("expected a problem noting the locked slot without a group")
	}
}

func TestEvaluateHonoursDistanceWeight(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE groups (group_id TEXT PRIMARY KEY, group_name TEXT, serves_saturday BOOLEAN, serves_sunday BOOLEAN, serves_holiday BOOLEAN, created_at TIMESTAMP);
		CREATE TABLE service_days (service_day_id TEXT PRIMARY KEY, service_date DATE, day_name TEXT, quarter TEXT, is_special BOOLEAN, special_name TEXT);
		CREATE TABLE service_slots (slot_id TEXT PRIMARY KEY, service_day_id TEXT, skip_slot INTEGER, problems TEXT, slot_type TEXT, slot_name TEXT, assigned_group_id TEXT);
		CREATE TABLE members (member_id TEXT PRIMARY KEY, member_name TEXT, group_id TEXT, is_leader BOOLEAN);
		CREATE TABLE member_availability (member_id TEXT, slot_id TEXT, availability_status TEXT);
		INSERT INTO groups VALUES ('g1', 'Gruppe A', 1, 1, 1, '2026-01-01');
		INSERT INTO groups VALUES ('g2', 'Gruppe B', 1, 1, 1, '2026-01-01');
		INSERT INTO members VALUES ('m1', 'A Leader', 'g1', 1), ('m2', 'A Member', 'g1', 0), ('m3', 'B Leader', 'g2', 1), ('m4', 'B Member', 'g2', 0);
		INSERT INTO service_days VALUES
			('d0', '2026-01-03', 'Saturday', 'Q1', 0, NULL),
			('d1', '2026-01-17', 'Saturday', 'Q1', 0, NULL),
			('d2', '2026-01-31', 'Saturday', 'Q1', 0, NULL),
			('d3', '2026-02-14', 'Saturday', 'Q1', 0, NULL),
			('d4', '2026-02-28', 'Saturday', 'Q1', 0, NULL),
			('d5', '2026-03-14', 'Saturday', 'Q1', 0, NULL);
		INSERT INTO service_slots VALUES
			('s0', 'd0', 0, NULL, 'morning', '', NULL),
			('s1', 'd1', 0, NULL, 'morning', '', NULL),
			('s2', 'd2', 0, NULL, 'morning', '', NULL),
			('s3', 'd3', 0, NULL, 'morning', '', NULL),
			('s4', 'd4', 0, NULL, 'morning', '', NULL),
			('s5', 'd5', 0, NULL, 'morning', '', NULL);
	`)
	if err != nil {
		t.Fatal(err)
	}

	app := &App{db: db}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	ctx, err := app.newScheduleContext(tx, "Q1", 2026, 50, 2)
	if err != nil {
		t.Fatal(err)
	}

	// Both plans have the same counts and no short gaps. Only the spacing inside
	// the quarter differs: even (28,28) vs uneven (14,56) and (14,14).
	even := map[string]string{"s0": "g1", "s1": "g2", "s2": "g1", "s3": "g2", "s4": "g1", "s5": "g2"}
	uneven := map[string]string{"s0": "g1", "s1": "g1", "s2": "g2", "s3": "g2", "s4": "g2", "s5": "g1"}

	ctx.fairness = 50
	if evenCost, unevenCost := ctx.evaluate(even), ctx.evaluate(uneven); evenCost >= unevenCost {
		t.Fatalf("distance-heavy slider should prefer even gaps: even=%f uneven=%f", evenCost, unevenCost)
	}

	ctx.fairness = 5
	if evenCost, unevenCost := ctx.evaluate(even), ctx.evaluate(uneven); evenCost != unevenCost {
		t.Fatalf("count-heavy slider should ignore gap evenness: even=%f uneven=%f", evenCost, unevenCost)
	}
}

func TestFallbackSaxonyHolidays(t *testing.T) {
	holidays := fallbackSaxonyHolidays()

	if len(holidays) == 0 {
		t.Fatal("fallbackSaxonyHolidays() returned no holidays")
	}
	for date, name := range holidays {
		if name == "" {
			t.Errorf("holiday %q has an empty name", date)
		}
	}
	if got := holidays["2026-10-03"]; got != "Tag der deutschen Einheit" {
		t.Errorf("fallback holiday for 2026-10-03 = %q, want %q",
			got, "Tag der deutschen Einheit")
	}
	for _, tc := range []struct{ date, name string }{
		{"2026-04-04", "langes Wochenende"},
		{"2026-12-24", "Heiligabend"},
		{"2027-03-26", "Karfreitag"},
		{"2027-03-27", "langes Wochenende"},
		{"2028-11-22", "Buß- und Bettag"},
		{"2029-12-31", "Silvester"},
	} {
		if got := holidays[tc.date]; got != tc.name {
			t.Errorf("fallback holiday for %s = %q, want %q", tc.date, got, tc.name)
		}
	}
}
