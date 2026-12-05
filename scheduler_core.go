package main

import (
	"database/sql"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	minimumGoodGapDays = 14
	// Weight of the gap-evenness term. Kept below the short-gap penalties so the
	// slider can spread services out without ever preferring a 7-day gap.
	gapSpreadPenalty = 200.0
)

// The scheduler works in three stages:
//
//  1. load all data once (groups, members, availability, fixed slots),
//  2. assign the quarter week by week,
//  3. repair obvious bad choices with local swaps.
//
// The important rules are ordered deliberately:
// hard constraints, no double weekend, complete groups, leader staffing,
// consecutive weekends, then fairness/distance.

type scheduleSlot struct {
	ID              string
	ServiceDayID    string
	ServiceDate     string
	Date            time.Time
	DayName         string
	SlotType        string
	IsSpecial       bool
	Skip            bool
	AssignedGroupID string
	WeekKey         string
}

type scheduleBlock struct {
	Key   string
	Slots []*scheduleSlot
}

type schedulerMember struct {
	ID     string
	Name   string
	Leader bool
}

type slotAvailability struct {
	Available        int
	LeadersAvailable int
	Total            int
	LeadersTotal     int
	MissingMembers   []string
	MissingLeaders   []string
}

type scheduleCandidate struct {
	Group          *GroupInfo
	Availability   *slotAvailability
	QuotaDeficit   int
	Missing        int
	LeadersMissing int
	GapTier        int
	Score          float64
}

type scheduleContext struct {
	fairness       int
	minimumMembers int

	slots        []*scheduleSlot
	groups       []*GroupInfo
	groupByID    map[string]*GroupInfo
	assignment   map[string]string
	availability map[string]map[string]*slotAvailability

	// knownDates contains outside assignments and locked in-quarter assignments.
	// It is updated during the greedy pass so later slots can see earlier choices.
	knownDates   map[string][]time.Time
	outsideDates map[string][]time.Time

	// Indexes and scratch buffers for evaluate, which is called thousands of
	// times per run and must not rebuild maps or re-format week keys.
	groupIndex        map[string]int
	weekIndex         map[string]int
	outsideWeekCounts []int
	evalCounts        []int
	evalWeekCounts    []int
	evalDates         [][]time.Time
	evalTargets       [][]time.Time

	problems map[string][]string
}

func isMissingTableError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

func getQuarterNumber(quarter string) (int, error) {
	q, err := strconv.Atoi(strings.TrimPrefix(quarter, "Q"))
	if err != nil || q < 1 || q > 4 {
		return 0, fmt.Errorf("invalid quarter %q", quarter)
	}
	return q, nil
}

func getQuarterRange(quarter string, year int) (time.Time, time.Time, error) {
	q, err := getQuarterNumber(quarter)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	start := time.Date(year, time.Month((q-1)*3+1), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 3, 0).AddDate(0, 0, -1)
	return start, end, nil
}

func weekKeyForDate(date time.Time) string {
	year, week := date.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

func parseServiceDate(value string) (time.Time, string) {
	dateString := value
	if len(dateString) > 10 {
		dateString = dateString[:10]
	}
	parsed, err := time.Parse("2006-01-02", dateString)
	if err != nil {
		return time.Time{}, dateString
	}
	return parsed, dateString
}

func previousDate(dates []time.Time, date time.Time) (time.Time, bool) {
	index := sort.Search(len(dates), func(i int) bool {
		return !dates[i].Before(date)
	})
	if index == 0 {
		return time.Time{}, false
	}
	return dates[index-1], true
}

func nextDate(dates []time.Time, date time.Time) (time.Time, bool) {
	index := sort.Search(len(dates), func(i int) bool {
		return dates[i].After(date)
	})
	if index >= len(dates) {
		return time.Time{}, false
	}
	return dates[index], true
}

func insertDateSorted(dates []time.Time, date time.Time) []time.Time {
	index := sort.Search(len(dates), func(i int) bool {
		return !dates[i].Before(date)
	})
	dates = append(dates, time.Time{})
	copy(dates[index+1:], dates[index:])
	dates[index] = date
	return dates
}

func sortDates(dates []time.Time) {
	sort.Slice(dates, func(i, j int) bool {
		return dates[i].Before(dates[j])
	})
}

func (a *App) ScheduleQuarterFair(quarter string, year int, fairness int, minimumMembers int) ([]string, error) {
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Clear all unlocked assignments for this quarter. Locked slots are kept and
	// act as fixed anchors for the new plan.
	_, err = tx.Exec(
		`UPDATE service_slots
		 SET assigned_group_id = NULL, problems = NULL
		 WHERE slot_id IN (
		 	SELECT ss.slot_id
		 	FROM service_slots ss
		 	JOIN service_days sd ON sd.service_day_id = ss.service_day_id
		 	WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? AND ss.skip_slot = 0
		 )`,
		quarter, strconv.Itoa(year),
	)
	if err != nil {
		return nil, err
	}

	ctx, err := a.newScheduleContext(tx, quarter, year, fairness, minimumMembers)
	if err != nil {
		return nil, err
	}

	if len(ctx.slots) == 0 {
		return []string{"No slots found for this quarter"}, nil
	}
	if len(ctx.groups) == 0 {
		return []string{"No groups found"}, nil
	}

	ctx.runGreedy()
	ctx.repair()
	ctx.finalizeProblems()

	if err := ctx.save(tx); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return ctx.flattenProblems(), nil
}

func (a *App) newScheduleContext(tx *sql.Tx, quarter string, year int, fairness int, minimumMembers int) (*scheduleContext, error) {
	start, end, err := getQuarterRange(quarter, year)
	if err != nil {
		return nil, err
	}

	slots, err := loadSchedulerSlots(tx, quarter, year)
	if err != nil {
		return nil, err
	}

	groups, groupByID, err := loadSchedulerGroups(tx)
	if err != nil {
		return nil, err
	}

	members, err := loadSchedulerMembers(tx)
	if err != nil {
		return nil, err
	}
	for _, group := range groups {
		group.TotalMembers = len(members[group.ID])
		for _, member := range members[group.ID] {
			if member.Leader {
				group.LeaderCount++
			}
		}
	}

	unavailable, err := loadSchedulerAvailability(tx, quarter, year)
	if err != nil {
		return nil, err
	}

	outside, inside, recent, err := loadSchedulerAssignments(tx, start, end)
	if err != nil {
		return nil, err
	}

	knownDates := make(map[string][]time.Time, len(groups))
	for _, group := range groups {
		dates := append([]time.Time{}, outside[group.ID]...)
		dates = append(dates, inside[group.ID]...)
		sortDates(dates)
		knownDates[group.ID] = dates
		group.RecentCount = recent[group.ID]
		group.ServiceCount = group.RecentCount
	}

	groupIndex := make(map[string]int, len(groups))
	for index, group := range groups {
		groupIndex[group.ID] = index
	}

	// The outside history never changes during a run, so its week occupancy is
	// computed once. evaluate then only adds the in-quarter assignments.
	weekIndex := make(map[string]int)
	for _, slot := range slots {
		if _, ok := weekIndex[slot.WeekKey]; !ok {
			weekIndex[slot.WeekKey] = len(weekIndex)
		}
	}
	for _, dates := range outside {
		for _, date := range dates {
			key := weekKeyForDate(date)
			if _, ok := weekIndex[key]; !ok {
				weekIndex[key] = len(weekIndex)
			}
		}
	}
	weekTotal := len(weekIndex)

	outsideWeekCounts := make([]int, len(groups)*weekTotal)
	for index, group := range groups {
		base := index * weekTotal
		for _, date := range outside[group.ID] {
			outsideWeekCounts[base+weekIndex[weekKeyForDate(date)]]++
		}
	}

	evalDates := make([][]time.Time, len(groups))
	evalTargets := make([][]time.Time, len(groups))
	for index, group := range groups {
		evalDates[index] = make([]time.Time, 0, len(outside[group.ID])+len(slots)+8)
		evalTargets[index] = make([]time.Time, 0, len(slots)+8)
	}

	ctx := &scheduleContext{
		fairness:          fairness,
		minimumMembers:    minimumMembers,
		slots:             slots,
		groups:            groups,
		groupByID:         groupByID,
		assignment:        make(map[string]string),
		knownDates:        knownDates,
		outsideDates:      outside,
		groupIndex:        groupIndex,
		weekIndex:         weekIndex,
		outsideWeekCounts: outsideWeekCounts,
		evalCounts:        make([]int, len(groups)),
		evalWeekCounts:    make([]int, len(groups)*weekTotal),
		evalDates:         evalDates,
		evalTargets:       evalTargets,
		problems:          make(map[string][]string),
	}

	ctx.availability = buildSlotAvailability(slots, groups, members, unavailable)

	// Locked in-quarter assignments are part of the starting load.
	for _, slot := range slots {
		if slot.AssignedGroupID == "" {
			continue
		}
		group := groupByID[slot.AssignedGroupID]
		if group == nil {
			continue
		}
		group.QuarterServiceCount++
		if slot.IsSpecial {
			group.HolidayCount++
		}
		switch slot.SlotType {
		case "morning":
			group.MorningCount++
		case "evening":
			group.EveningCount++
		}
	}

	// Every group gets the same target, with the remainder going to the groups
	// that currently have the fewest services. This keeps the counts within one
	// of each other even when some groups are only partially available.
	if len(groups) > 0 {
		baseTarget := len(slots) / len(groups)
		remainder := len(slots) % len(groups)
		for _, group := range groups {
			group.TargetCount = baseTarget
		}
		targetOrder := append([]*GroupInfo(nil), groups...)
		sort.SliceStable(targetOrder, func(i, j int) bool {
			if targetOrder[i].QuarterServiceCount != targetOrder[j].QuarterServiceCount {
				return targetOrder[i].QuarterServiceCount < targetOrder[j].QuarterServiceCount
			}
			if targetOrder[i].RecentCount != targetOrder[j].RecentCount {
				return targetOrder[i].RecentCount < targetOrder[j].RecentCount
			}
			return targetOrder[i].Name < targetOrder[j].Name
		})
		for index := 0; index < remainder && index < len(targetOrder); index++ {
			targetOrder[index].TargetCount++
		}
	}

	return ctx, nil
}

func loadSchedulerSlots(tx *sql.Tx, quarter string, year int) ([]*scheduleSlot, error) {
	rows, err := tx.Query(
		`SELECT ss.slot_id, ss.skip_slot, IFNULL(ss.assigned_group_id, ''),
		        ss.service_day_id, sd.service_date, sd.is_special, sd.day_name, ss.slot_type
		 FROM service_slots ss
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		 WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ?
		 ORDER BY sd.service_date, CASE WHEN ss.slot_type = 'morning' THEN 0 ELSE 1 END`,
		quarter, strconv.Itoa(year),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var slots []*scheduleSlot
	for rows.Next() {
		var slotID, assignedGroupID, serviceDayID, serviceDate, dayName, slotType string
		var skipSlot int
		var isSpecial bool

		if err := rows.Scan(&slotID, &skipSlot, &assignedGroupID, &serviceDayID, &serviceDate, &isSpecial, &dayName, &slotType); err != nil {
			log.Printf("Skipping slot select because %v\n", err)
			continue
		}

		date, dateString := parseServiceDate(serviceDate)
		if date.IsZero() {
			continue
		}

		slots = append(slots, &scheduleSlot{
			ID:              slotID,
			ServiceDayID:    serviceDayID,
			ServiceDate:     dateString,
			Date:            date,
			DayName:         dayName,
			SlotType:        slotType,
			IsSpecial:       isSpecial,
			Skip:            skipSlot != 0,
			AssignedGroupID: assignedGroupID,
			WeekKey:         weekKeyForDate(date),
		})
	}
	return slots, rows.Err()
}

func loadSchedulerGroups(tx *sql.Tx) ([]*GroupInfo, map[string]*GroupInfo, error) {
	rows, err := tx.Query(
		`SELECT group_id, group_name, serves_saturday, serves_sunday, serves_holiday
		 FROM groups
		 ORDER BY created_at`,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var groups []*GroupInfo
	groupByID := make(map[string]*GroupInfo)
	for rows.Next() {
		group := &GroupInfo{}
		if err := rows.Scan(&group.ID, &group.Name, &group.ServesSaturday, &group.ServesSunday, &group.ServesHoliday); err != nil {
			continue
		}
		groups = append(groups, group)
		groupByID[group.ID] = group
	}
	return groups, groupByID, rows.Err()
}

func loadSchedulerMembers(tx *sql.Tx) (map[string][]schedulerMember, error) {
	rows, err := tx.Query(`SELECT member_id, member_name, group_id, is_leader FROM members`)
	if err != nil {
		if isMissingTableError(err) {
			log.Printf("Scheduler: members table is missing, treating all groups as empty")
			return map[string][]schedulerMember{}, nil
		}
		return nil, err
	}
	defer rows.Close()

	members := make(map[string][]schedulerMember)
	for rows.Next() {
		var member schedulerMember
		var groupID string
		if err := rows.Scan(&member.ID, &member.Name, &groupID, &member.Leader); err != nil {
			continue
		}
		members[groupID] = append(members[groupID], member)
	}
	return members, rows.Err()
}

func loadSchedulerAvailability(tx *sql.Tx, quarter string, year int) (map[string]map[string]bool, error) {
	rows, err := tx.Query(
		`SELECT ma.member_id, ma.slot_id
		 FROM member_availability ma
		 JOIN service_slots ss ON ss.slot_id = ma.slot_id
		 JOIN service_days sd ON sd.service_day_id = ss.service_day_id
		 WHERE ma.availability_status = 'unavailable'
		   AND sd.quarter = ? AND strftime('%Y', sd.service_date) = ?`,
		quarter, strconv.Itoa(year),
	)
	if err != nil {
		if isMissingTableError(err) {
			log.Printf("Scheduler: member_availability table is missing, treating everyone as available")
			return map[string]map[string]bool{}, nil
		}
		return nil, err
	}
	defer rows.Close()

	unavailable := make(map[string]map[string]bool)
	for rows.Next() {
		var memberID, slotID string
		if err := rows.Scan(&memberID, &slotID); err != nil {
			continue
		}
		if unavailable[slotID] == nil {
			unavailable[slotID] = make(map[string]bool)
		}
		unavailable[slotID][memberID] = true
	}
	return unavailable, rows.Err()
}

func loadSchedulerAssignments(tx *sql.Tx, start, end time.Time) (map[string][]time.Time, map[string][]time.Time, map[string]int, error) {
	rows, err := tx.Query(
		`SELECT ss.assigned_group_id, sd.service_date, ss.slot_type
		 FROM service_slots ss
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		 WHERE ss.assigned_group_id IS NOT NULL AND ss.assigned_group_id <> ''
		 ORDER BY sd.service_date`,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	outside := make(map[string][]time.Time)
	inside := make(map[string][]time.Time)
	recent := make(map[string]int)
	recentCutoff := start.AddDate(0, -6, 0)

	for rows.Next() {
		var groupID, serviceDate, slotType string
		if err := rows.Scan(&groupID, &serviceDate, &slotType); err != nil {
			continue
		}
		date, _ := parseServiceDate(serviceDate)
		if date.IsZero() {
			continue
		}

		if date.Before(start) {
			outside[groupID] = append(outside[groupID], date)
			if !date.Before(recentCutoff) {
				recent[groupID]++
			}
			continue
		}
		if date.After(end) {
			outside[groupID] = append(outside[groupID], date)
			continue
		}
		inside[groupID] = append(inside[groupID], date)
	}

	for groupID := range outside {
		sortDates(outside[groupID])
	}
	for groupID := range inside {
		sortDates(inside[groupID])
	}
	return outside, inside, recent, rows.Err()
}

func buildSlotAvailability(slots []*scheduleSlot, groups []*GroupInfo, members map[string][]schedulerMember, unavailable map[string]map[string]bool) map[string]map[string]*slotAvailability {
	availability := make(map[string]map[string]*slotAvailability, len(slots))
	for _, slot := range slots {
		availability[slot.ID] = make(map[string]*slotAvailability, len(groups))
		blocked := unavailable[slot.ID]

		for _, group := range groups {
			info := &slotAvailability{Total: len(members[group.ID])}
			for _, member := range members[group.ID] {
				if member.Leader {
					info.LeadersTotal++
				}
				if blocked != nil && blocked[member.ID] {
					if member.Leader {
						info.MissingLeaders = append(info.MissingLeaders, member.Name)
					} else {
						info.MissingMembers = append(info.MissingMembers, member.Name)
					}
					continue
				}
				info.Available++
				if member.Leader {
					info.LeadersAvailable++
				}
			}
			availability[slot.ID][group.ID] = info
		}
	}
	return availability
}

func (c *scheduleContext) canServeSlot(slot *scheduleSlot, group *GroupInfo, info *slotAvailability) bool {
	if group == nil || info == nil {
		return false
	}
	if slot.IsSpecial && !group.ServesHoliday {
		return false
	}
	switch slot.Date.Weekday() {
	case time.Saturday:
		if !group.ServesSaturday {
			return false
		}
	case time.Sunday:
		if !group.ServesSunday {
			return false
		}
	}

	if group.TotalMembers == 0 || group.LeaderCount == 0 {
		return false
	}
	if info.Total == 0 || info.Available == 0 {
		return false
	}
	if info.LeadersTotal == 0 || info.LeadersAvailable == 0 {
		return false
	}
	return true
}

func (c *scheduleContext) runGreedy() {
	blocks := buildScheduleBlocks(c.slots)
	outsideWeeks := make(map[string]map[string]bool)
	for groupID, dates := range c.outsideDates {
		for _, date := range dates {
			key := weekKeyForDate(date)
			if outsideWeeks[key] == nil {
				outsideWeeks[key] = make(map[string]bool)
			}
			outsideWeeks[key][groupID] = true
		}
	}

	for _, block := range blocks {
		used := make(map[string]bool)
		for groupID := range outsideWeeks[block.Key] {
			used[groupID] = true
		}

		var toAssign []*scheduleSlot
		for _, slot := range block.Slots {
			if !slot.Skip {
				toAssign = append(toAssign, slot)
				continue
			}
			if slot.AssignedGroupID == "" {
				// A lock without a group cannot be honoured. Unlock it and let the
				// normal scheduler fill it.
				slot.Skip = false
				c.problems[slot.ID] = append(c.problems[slot.ID],
					fmt.Sprintf("%s %s: locked slot had no group, unlocked", slot.ServiceDate, slot.SlotType))
				toAssign = append(toAssign, slot)
				continue
			}
			c.assignment[slot.ID] = slot.AssignedGroupID
			used[slot.AssignedGroupID] = true
		}

		// Always take the most constrained remaining slot first. Recomputing
		// this after each assignment matters when two slots share the only
		// suitable group.
		for len(toAssign) > 0 {
			bestIndex := 0
			bestCount := c.countAvailableCandidates(toAssign[0], used)
			for index := 1; index < len(toAssign); index++ {
				count := c.countAvailableCandidates(toAssign[index], used)
				if count < bestCount {
					bestIndex = index
					bestCount = count
				}
			}

			slot := toAssign[bestIndex]
			toAssign = append(toAssign[:bestIndex], toAssign[bestIndex+1:]...)

			chosen, _, _ := c.chooseCandidate(slot, used)
			if chosen == nil {
				continue
			}

			c.assignment[slot.ID] = chosen.Group.ID
			c.applyAssignment(slot, chosen.Group)
			used[chosen.Group.ID] = true
		}
	}
}

func buildScheduleBlocks(slots []*scheduleSlot) []*scheduleBlock {
	var blocks []*scheduleBlock
	index := make(map[string]*scheduleBlock)
	for _, slot := range slots {
		block := index[slot.WeekKey]
		if block == nil {
			block = &scheduleBlock{Key: slot.WeekKey}
			index[slot.WeekKey] = block
			blocks = append(blocks, block)
		}
		block.Slots = append(block.Slots, slot)
	}
	return blocks
}

func (c *scheduleContext) countAvailableCandidates(slot *scheduleSlot, used map[string]bool) int {
	count := 0
	for _, group := range c.groups {
		if used[group.ID] {
			continue
		}
		if !c.canServeSlot(slot, group, c.availability[slot.ID][group.ID]) {
			continue
		}
		if c.tooClose(slot, group.ID) {
			continue
		}
		count++
	}
	return count
}

func (c *scheduleContext) chooseCandidate(slot *scheduleSlot, used map[string]bool) (*scheduleCandidate, bool, bool) {
	candidates := c.candidatesForSlot(slot, used, true, true)
	relaxedClose := false
	relaxedWeek := false

	if len(candidates) == 0 {
		// The only remaining options are groups that served this long weekend
		// in another ISO week, or groups already used in this week. Try the
		// less severe relaxation first.
		candidates = c.candidatesForSlot(slot, used, true, false)
		relaxedClose = true
	}
	if len(candidates) == 0 && len(used) > 0 {
		candidates = c.candidatesForSlot(slot, used, false, false)
		relaxedWeek = true
	}
	if len(candidates) == 0 {
		return nil, relaxedWeek, relaxedClose
	}
	return bestCandidate(candidates), relaxedWeek, relaxedClose
}

func (c *scheduleContext) candidatesForSlot(slot *scheduleSlot, used map[string]bool, honourUsed bool, honourClose bool) []*scheduleCandidate {
	var candidates []*scheduleCandidate

	for _, group := range c.groups {
		if honourUsed && used[group.ID] {
			continue
		}
		info := c.availability[slot.ID][group.ID]
		if !c.canServeSlot(slot, group, info) {
			continue
		}
		if honourClose && c.tooClose(slot, group.ID) {
			continue
		}

		candidates = append(candidates, c.scoreCandidate(slot, group, info))
	}
	return candidates
}

// tooClose catches the short gap that spans an ISO-week boundary, e.g. Good
// Friday and Easter Monday. Such a pair is the same long weekend even though
// ISO week numbers differ.
func (c *scheduleContext) tooClose(slot *scheduleSlot, groupID string) bool {
	if previous, ok := previousDate(c.knownDates[groupID], slot.Date); ok {
		if slot.Date.Sub(previous).Hours()/24 < 4 {
			return true
		}
	}
	if next, ok := nextDate(c.knownDates[groupID], slot.Date); ok {
		if next.Sub(slot.Date).Hours()/24 < 4 {
			return true
		}
	}
	return false
}

// weights turns the single 5..50 slider into the two competing goals. They sum
// to 1, so the default sits in the middle of both.
func (c *scheduleContext) weights() (fairness, distance float64) {
	fairness = (50 - float64(c.fairness)) / 45
	distance = (float64(c.fairness) - 5) / 45
	return fairness, distance
}

func (c *scheduleContext) scoreCandidate(slot *scheduleSlot, group *GroupInfo, info *slotAvailability) *scheduleCandidate {
	gapPrevious := float64(minimumGoodGapDays)
	if previous, ok := previousDate(c.knownDates[group.ID], slot.Date); ok {
		gapPrevious = slot.Date.Sub(previous).Hours() / 24
	}

	gapNext := -1.0
	if next, ok := nextDate(c.knownDates[group.ID], slot.Date); ok {
		gapNext = next.Sub(slot.Date).Hours() / 24
	}

	gapPenalty := 0.0
	addGapPenalty := func(gap float64) {
		switch {
		case gap < 7:
			gapPenalty += 1000
		case gap < minimumGoodGapDays:
			gapPenalty += 300
		}
	}
	addGapPenalty(gapPrevious)
	minGap := gapPrevious
	if gapNext >= 0 {
		addGapPenalty(gapNext)
		if gapNext < minGap {
			minGap = gapNext
		}
	}

	gapTier := 0
	if minGap < 4 {
		gapTier = 2
	} else if minGap < minimumGoodGapDays {
		gapTier = 1
	}

	loadScore := float64(group.QuarterServiceCount)*10 + float64(group.RecentCount)*1.5
	gapReward := math.Min(gapPrevious, float64(minimumGoodGapDays)) / float64(minimumGoodGapDays) * 100

	fairnessWeight, distanceWeight := c.weights()

	score := (0.3+0.7*fairnessWeight)*loadScore -
		(0.3+0.7*distanceWeight)*gapReward + gapPenalty

	if slot.IsSpecial {
		score += float64(group.HolidayCount) * 15
	}
	if slot.SlotType == "morning" {
		score += float64(group.MorningCount) * 2
	} else {
		score += float64(group.EveningCount) * 2
	}

	leadersMissing := info.LeadersTotal - info.LeadersAvailable
	score += float64(leadersMissing) * 20

	return &scheduleCandidate{
		Group:          group,
		Availability:   info,
		QuotaDeficit:   group.TargetCount - group.QuarterServiceCount,
		Missing:        info.Total - info.Available,
		LeadersMissing: leadersMissing,
		GapTier:        gapTier,
		Score:          score,
	}
}

func bestCandidate(candidates []*scheduleCandidate) *scheduleCandidate {
	sort.SliceStable(candidates, func(i, j int) bool {
		// Groups below their target are served first, otherwise the counts
		// drift apart. Among those, spacing is more important than which group
		// has the larger deficit, because both still need more services.
		leftUnderTarget := candidates[i].QuotaDeficit > 0
		rightUnderTarget := candidates[j].QuotaDeficit > 0
		if leftUnderTarget != rightUnderTarget {
			return leftUnderTarget
		}
		if candidates[i].GapTier != candidates[j].GapTier {
			return candidates[i].GapTier < candidates[j].GapTier
		}
		if candidates[i].QuotaDeficit != candidates[j].QuotaDeficit {
			return candidates[i].QuotaDeficit > candidates[j].QuotaDeficit
		}
		if candidates[i].Missing != candidates[j].Missing {
			return candidates[i].Missing < candidates[j].Missing
		}
		if candidates[i].Missing > 0 && candidates[i].Availability.Available != candidates[j].Availability.Available {
			return candidates[i].Availability.Available > candidates[j].Availability.Available
		}
		if candidates[i].LeadersMissing != candidates[j].LeadersMissing {
			return candidates[i].LeadersMissing < candidates[j].LeadersMissing
		}
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score < candidates[j].Score
		}
		return candidates[i].Group.Name < candidates[j].Group.Name
	})
	return candidates[0]
}

func (c *scheduleContext) applyAssignment(slot *scheduleSlot, group *GroupInfo) {
	group.QuarterServiceCount++
	if slot.IsSpecial {
		group.HolidayCount++
	}
	switch slot.SlotType {
	case "morning":
		group.MorningCount++
	case "evening":
		group.EveningCount++
	}
	c.knownDates[group.ID] = insertDateSorted(c.knownDates[group.ID], slot.Date)
}

func (c *scheduleContext) repair() {
	unlocked := make([]*scheduleSlot, 0, len(c.slots))
	for _, slot := range c.slots {
		if !slot.Skip {
			unlocked = append(unlocked, slot)
		}
	}
	if len(unlocked) == 0 {
		return
	}

	currentCost := c.evaluate(c.assignment)
	for pass := 0; pass < 8; pass++ {
		improved := false

		// Try replacing one slot at a time. This is also how unassigned slots
		// get filled after the greedy pass.
		for _, slot := range unlocked {
			current := c.assignment[slot.ID]
			for _, group := range c.groups {
				if group.ID == current {
					continue
				}
				if !c.canServeSlot(slot, group, c.availability[slot.ID][group.ID]) {
					continue
				}
				c.assignment[slot.ID] = group.ID
				cost := c.evaluate(c.assignment)
				if cost+1e-9 < currentCost {
					currentCost = cost
					current = group.ID
					improved = true
				} else {
					if current == "" {
						delete(c.assignment, slot.ID)
					} else {
						c.assignment[slot.ID] = current
					}
				}
			}
		}

		// Swap assignments between two unlocked slots. This removes many
		// consecutive-weekend mistakes without changing the number of services.
		for i := 0; i < len(unlocked); i++ {
			left := unlocked[i]
			for j := i + 1; j < len(unlocked); j++ {
				leftGroupID := c.assignment[left.ID]
				if leftGroupID == "" {
					break
				}
				right := unlocked[j]
				rightGroupID := c.assignment[right.ID]
				if rightGroupID == "" || rightGroupID == leftGroupID {
					continue
				}

				leftGroup := c.groupByID[rightGroupID]
				rightGroup := c.groupByID[leftGroupID]
				if !c.canServeSlot(left, leftGroup, c.availability[left.ID][rightGroupID]) ||
					!c.canServeSlot(right, rightGroup, c.availability[right.ID][leftGroupID]) {
					continue
				}

				c.assignment[left.ID] = rightGroupID
				c.assignment[right.ID] = leftGroupID
				cost := c.evaluate(c.assignment)
				if cost+1e-9 < currentCost {
					currentCost = cost
					improved = true
				} else {
					c.assignment[left.ID] = leftGroupID
					c.assignment[right.ID] = rightGroupID
				}
			}
		}

		if !improved {
			break
		}
	}
}

func (c *scheduleContext) evaluate(assignment map[string]string) float64 {
	const (
		hardPenalty             = 1e15
		unassignedPenalty       = 1e14
		sameWeekendPenalty      = 1e12
		quotaPenalty            = 1e9
		missingMemberPenalty    = 1e8
		leaderMissingPenalty    = 1e7
		belowMinimumPenalty     = 5e6
		gapUnderSevenPenalty    = 1e6
		gapUnderFourteenPenalty = 1e5
	)

	cost := 0.0
	weekTotal := len(c.weekIndex)

	counts := c.evalCounts
	for index := range counts {
		counts[index] = 0
	}
	weekCounts := c.evalWeekCounts
	copy(weekCounts, c.outsideWeekCounts)

	// Reuse the scratch slices: start with the fixed outside history, then add
	// the in-quarter dates while walking the slots.
	dates := c.evalDates
	targets := c.evalTargets
	for index, group := range c.groups {
		dates[index] = append(dates[index][:0], c.outsideDates[group.ID]...)
		targets[index] = targets[index][:0]
	}

	for _, slot := range c.slots {
		groupID := assignment[slot.ID]
		if groupID == "" {
			if !slot.Skip {
				cost += unassignedPenalty
			}
			continue
		}

		index, ok := c.groupIndex[groupID]
		if !ok {
			continue
		}

		counts[index]++
		targets[index] = append(targets[index], slot.Date)
		dates[index] = append(dates[index], slot.Date)
		if week, ok := c.weekIndex[slot.WeekKey]; ok {
			weekCounts[index*weekTotal+week]++
		}

		group := c.groups[index]
		info := c.availability[slot.ID][groupID]
		if !c.canServeSlot(slot, group, info) {
			cost += hardPenalty
			continue
		}

		if info.Available < c.minimumMembers {
			cost += belowMinimumPenalty
		}
		cost += float64(info.Total-info.Available) * missingMemberPenalty
		cost += float64(info.LeadersTotal-info.LeadersAvailable) * leaderMissingPenalty
	}

	quotaDeviation := 0.0
	for index, group := range c.groups {
		diff := float64(counts[index] - group.TargetCount)
		quotaDeviation += diff * diff
	}
	cost += quotaDeviation * quotaPenalty

	for _, count := range weekCounts {
		if count > 1 {
			cost += float64(count-1) * sameWeekendPenalty
		}
	}

	fairnessWeight, distanceWeight := c.weights()

	for index := range c.groups {
		groupDates := dates[index]
		sortDates(groupDates)

		for i := 1; i < len(groupDates); i++ {
			gap := groupDates[i].Sub(groupDates[i-1]).Hours() / 24
			if gap < 7 {
				cost += gapUnderSevenPenalty
			} else if gap < minimumGoodGapDays {
				cost += gapUnderFourteenPenalty
			}
		}

		// The distance side of the slider spreads the in-quarter services
		// evenly. Boundary gaps are already covered by the penalties above.
		if distanceWeight <= 0 {
			continue
		}
		groupTargets := targets[index]
		if len(groupTargets) < 2 {
			continue
		}
		sortDates(groupTargets)
		meanGap := groupTargets[len(groupTargets)-1].Sub(groupTargets[0]).Hours() / 24 / float64(len(groupTargets)-1)
		spread := 0.0
		for i := 1; i < len(groupTargets); i++ {
			diff := groupTargets[i].Sub(groupTargets[i-1]).Hours()/24 - meanGap
			spread += diff * diff
		}
		cost += spread * gapSpreadPenalty * distanceWeight
	}

	if len(c.groups) > 0 {
		mean := 0.0
		for index := range c.groups {
			mean += float64(counts[index])
		}
		mean /= float64(len(c.groups))

		variance := 0.0
		recentPenalty := 0.0
		for index, group := range c.groups {
			diff := float64(counts[index]) - mean
			variance += diff * diff
			recentPenalty += float64(counts[index]) * float64(group.RecentCount)
		}
		cost += variance * 1000 * (0.3 + 0.7*fairnessWeight)
		cost += recentPenalty * 2
	}

	return cost
}

func (c *scheduleContext) finalizeProblems() {
	for _, slot := range c.slots {
		if slot.Skip && slot.AssignedGroupID != "" {
			// A manually locked slot keeps its old problem text.
			continue
		}

		chosen := c.assignment[slot.ID]
		lastResort := false
		if chosen != "" {
			info := c.availability[slot.ID][chosen]
			if info != nil && info.Available < c.minimumMembers {
				lastResort = true
			}
		}

		c.problems[slot.ID] = append(c.problems[slot.ID], c.availabilityProblems(slot)...)
		if chosen == "" {
			c.problems[slot.ID] = append(c.problems[slot.ID],
				fmt.Sprintf("%s %s: No eligible or last resort groups", slot.ServiceDate, slot.SlotType))
			continue
		}

		if lastResort {
			group := c.groupByID[chosen]
			if group != nil {
				c.problems[slot.ID] = append(c.problems[slot.ID],
					fmt.Sprintf("%s %s: %s below preferred minimum attendance, used to keep counts balanced", slot.ServiceDate, slot.SlotType, group.Name))
			}
		}
		if c.sameWeekendConflict(slot, chosen) {
			group := c.groupByID[chosen]
			if group != nil {
				c.problems[slot.ID] = append(c.problems[slot.ID],
					fmt.Sprintf("%s %s: %s already serves this weekend", slot.ServiceDate, slot.SlotType, group.Name))
			}
		} else if gap, conflict := c.shortGapConflict(slot, chosen); conflict {
			group := c.groupByID[chosen]
			if group != nil {
				c.problems[slot.ID] = append(c.problems[slot.ID],
					fmt.Sprintf("%s %s: %s has another service only %d days away", slot.ServiceDate, slot.SlotType, group.Name, gap))
			}
		}
	}
}

func (c *scheduleContext) shortGapConflict(slot *scheduleSlot, groupID string) (int, bool) {
	if groupID == "" {
		return 0, false
	}

	minGap := 0
	check := func(date time.Time) {
		gap := int(date.Sub(slot.Date).Hours() / 24)
		if gap < 0 {
			gap = -gap
		}
		if gap == 0 {
			return
		}
		if minGap == 0 || gap < minGap {
			minGap = gap
		}
	}

	for _, date := range c.outsideDates[groupID] {
		check(date)
	}
	for _, other := range c.slots {
		if other.ID == slot.ID {
			continue
		}
		if c.assignment[other.ID] == groupID {
			check(other.Date)
		}
	}

	if minGap > 0 && minGap < 14 {
		return minGap, true
	}
	return 0, false
}

func (c *scheduleContext) availabilityProblems(slot *scheduleSlot) []string {
	var problems []string

	for _, group := range c.groups {
		info := c.availability[slot.ID][group.ID]
		if slot.IsSpecial && !group.ServesHoliday {
			problems = append(problems, fmt.Sprintf("%s %s: %s does not serve holidays", slot.ServiceDate, slot.SlotType, group.Name))
			continue
		}
		switch slot.Date.Weekday() {
		case time.Saturday:
			if !group.ServesSaturday {
				problems = append(problems, fmt.Sprintf("%s %s: %s does not serve saturdays", slot.ServiceDate, slot.SlotType, group.Name))
				continue
			}
		case time.Sunday:
			if !group.ServesSunday {
				problems = append(problems, fmt.Sprintf("%s %s: %s does not serve sundays", slot.ServiceDate, slot.SlotType, group.Name))
				continue
			}
		}

		if group.TotalMembers == 0 || group.LeaderCount == 0 {
			problems = append(problems, fmt.Sprintf("%s %s: %s has no members or leaders configured", slot.ServiceDate, slot.SlotType, group.Name))
			continue
		}

		if info.Available == 0 {
			problems = append(problems, fmt.Sprintf("%s %s: %s (%d/%d) no available members", slot.ServiceDate, slot.SlotType, group.Name, info.Available, info.Total))
			continue
		}

		if info.Available < c.minimumMembers {
			problems = append(problems, fmt.Sprintf("%s %s: %s (%d/%d) below preferred minimum %d", slot.ServiceDate, slot.SlotType, group.Name, info.Available, info.Total, c.minimumMembers))
		}

		if info.LeadersAvailable == 0 {
			problems = append(problems, fmt.Sprintf("%s %s: %s (%d/%d) leaders available", slot.ServiceDate, slot.SlotType, group.Name, info.LeadersAvailable, info.LeadersTotal))
			problems = append(problems, fmt.Sprintf("%s %s: %s missing leaders: [%s]", slot.ServiceDate, slot.SlotType, group.Name, strings.Join(info.MissingLeaders, ";")))
		} else if info.LeadersTotal > info.LeadersAvailable {
			problems = append(problems, fmt.Sprintf("%s %s: %s (%d/%d) leaders available", slot.ServiceDate, slot.SlotType, group.Name, info.LeadersAvailable, info.LeadersTotal))
			problems = append(problems, fmt.Sprintf("%s %s: %s missing leaders: [%s]", slot.ServiceDate, slot.SlotType, group.Name, strings.Join(info.MissingLeaders, ";")))
		}

		if info.Total > info.Available {
			problems = append(problems, fmt.Sprintf("%s %s: %s (%d/%d) members available", slot.ServiceDate, slot.SlotType, group.Name, info.Available, info.Total))
			if len(info.MissingMembers) > 0 {
				problems = append(problems, fmt.Sprintf("%s %s: %s missing: [%s]", slot.ServiceDate, slot.SlotType, group.Name, strings.Join(info.MissingMembers, ";")))
			}
		}
	}

	return problems
}

func (c *scheduleContext) sameWeekendConflict(slot *scheduleSlot, groupID string) bool {
	if groupID == "" {
		return false
	}
	for _, date := range c.outsideDates[groupID] {
		if weekKeyForDate(date) == slot.WeekKey {
			return true
		}
	}
	for _, other := range c.slots {
		if other.ID == slot.ID || other.WeekKey != slot.WeekKey {
			continue
		}
		if c.assignment[other.ID] == groupID {
			return true
		}
	}
	return false
}

func (c *scheduleContext) flattenProblems() []string {
	var problems []string
	for _, slot := range c.slots {
		problems = append(problems, c.problems[slot.ID]...)
	}
	return problems
}

func (c *scheduleContext) save(tx *sql.Tx) error {
	for _, slot := range c.slots {
		if slot.Skip && slot.AssignedGroupID != "" {
			continue
		}

		groupID := c.assignment[slot.ID]
		var assigned any
		if groupID != "" {
			assigned = groupID
		}

		_, err := tx.Exec(
			`UPDATE service_slots
			 SET assigned_group_id = ?, problems = ?, skip_slot = ?
			 WHERE slot_id = ?`,
			assigned, strings.Join(c.problems[slot.ID], ";"), 0, slot.ID,
		)
		if err != nil {
			return err
		}
	}
	return nil
}
