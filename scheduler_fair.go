package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// Relocates element at s[x] to the end ov the slice.
// Modifies `s` in place
func shiftEnd[T any](s []T, x int) []T {
	if x < 0 {
		return s
	}
	if x >= len(s)-1 {
		return s
	}
	tmp := s[x]
	// No allocation since the new slice fits capacity
	s = append(s[:x], s[x+1:]...)
	// append to the end
	// no allocation, the new slice fits the capacity
	s = append(s, tmp)
	return s
}

// RunScheduleQuarter - HTTP handler to generate fair schedule for a quarter
func (a *App) RunScheduleQuarter(c *gin.Context) {
	var req struct {
		Quarter        string `json:"quarter" binding:"required"`
		Year           int    `json:"year" binding:"required"`
		Fairness       int    `json:"fairness" binding:"required"`
		MinimumMembers int    `json:"minimumMembers" binding:"required"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	// Run the fair scheduling algorithm
	problems, err := a.ScheduleQuarterFair(req.Quarter, req.Year, req.Fairness, req.MinimumMembers)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Get stats for response
	stats, _ := a.getScheduleStatsInternal(req.Quarter, fmt.Sprintf("%d", req.Year))

	c.JSON(http.StatusOK, gin.H{
		"success":  true,
		"message":  fmt.Sprintf("Schedule generated for %s %d", req.Quarter, req.Year),
		"problems": problems,
		"stats":    stats,
	})
}

// GetScheduleDetails - Get all slots with assignments for a quarter
func (a *App) GetScheduleDetails(c *gin.Context) {
	quarter := c.Param("quarter")
	year := c.Param("year")

	year_int, err := strconv.Atoi(year)
	if err == nil {
		a.GenerateServiceDaysIfNotExist(year_int)
	}

	rows, err := a.db.Query(
		`SELECT ss.slot_id, ss.slot_type, ss.skip_slot, ss.problems, sd.service_date, sd.day_name, sd.is_special, sd.special_name, ss.assigned_group_id, COALESCE(g.group_name, 'unassigned') as group_name 
		FROM service_slots ss 
		JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		LEFT JOIN groups g ON ss.assigned_group_id = g.group_id 
		WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? 
		ORDER BY sd.service_date, CASE WHEN ss.slot_type = 'morning' THEN 0 ELSE 1 END`,
		quarter, year,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer rows.Close()

	var slots []map[string]any

	for rows.Next() {
		var slotID, slotType, serviceDate, dayName, groupName string
		var groupID, problems, specialName sql.NullString
		var isSpecial, skip_slot bool

		if err := rows.Scan(&slotID, &slotType, &skip_slot, &problems, &serviceDate, &dayName, &isSpecial, &specialName, &groupID, &groupName); err != nil {
			continue
		}

		// Get members for this group
		var members []string
		if groupID.Valid && groupID.String != "" {
			memRows, _ := a.db.Query(
				`SELECT member_name FROM members WHERE group_id = ?`,
				groupID.String,
			)
			defer memRows.Close()

			for memRows.Next() {
				var name string
				if err := memRows.Scan(&name); err == nil {
					members = append(members, name)
				}
			}
		}

		// Handle special_name - convert NULL to empty string but keep the value if present
		specialNameStr := ""
		if specialName.Valid {
			specialNameStr = specialName.String
		}

		problemsStr := ""
		if problems.Valid {
			problemsStr = problems.String
		}

		slot := map[string]any{
			"slot_id":           slotID,
			"slot_type":         slotType,
			"skip_slot":         skip_slot,
			"problems":          problemsStr,
			"service_date":      serviceDate,
			"day_name":          dayName,
			"is_special":        isSpecial,
			"special_name":      specialNameStr,
			"assigned_group":    groupName,
			"assigned_group_id": groupID.String,
			"assigned_members":  members,
		}

		slots = append(slots, slot)
	}

	c.JSON(http.StatusOK, slots)
}

// GetScheduleStatsHandler - HTTP handler for schedule stats
func (a *App) GetScheduleStatsHandler(c *gin.Context) {
	quarter := c.Param("quarter")
	year := c.Param("year")

	stats, err := a.getScheduleStatsInternal(quarter, year)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, stats)
}

// Internal stats calculation
func (a *App) getScheduleStatsInternal(quarter string, year string) (map[string]any, error) {
	stats := make(map[string]any)
	stats["quarter"] = quarter
	stats["year"] = year
	stats["total_slots"] = 0
	stats["assigned_slots"] = 0
	stats["unassigned_slots"] = 0
	stats["services_per_group"] = make(map[string]int)
	stats["mornings_per_group"] = make(map[string]int)
	stats["evenings_per_group"] = make(map[string]int)
	stats["created_at_per_group"] = make(map[string]string)
	stats["holidays_per_group"] = make(map[string]int)

	// Count total and assigned slots
	var totalSlots, assignedSlots int
	a.db.QueryRow(
		`SELECT COUNT(ss.slot_id), COUNT(CASE WHEN ss.assigned_group_id IS NOT NULL THEN 1 END) 
		FROM service_slots ss 
		JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? AND ss.skip_slot == FALSE`,
		quarter, year,
	).Scan(&totalSlots, &assignedSlots)

	stats["total_slots"] = totalSlots
	stats["assigned_slots"] = assignedSlots
	stats["unassigned_slots"] = totalSlots - assignedSlots

	// Services per group
	rows, err := a.db.Query(
		`SELECT g.group_name, COUNT(ss.slot_id) as count, g.created_at, COUNT(CASE WHEN ss.slot_type == "morning" then 1 ELSE null END) AS mornings_per_group, COUNT(CASE WHEN ss.slot_type == "evening" then 1 ELSE null END) AS evenings_per_group
		FROM groups g 
		LEFT JOIN service_slots ss ON g.group_id = ss.assigned_group_id 
		LEFT JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? 
		GROUP BY g.group_id, g.group_name 
		ORDER BY g.created_at DESC`,
		quarter, year,
	)

	if err == nil {
		defer rows.Close()

		servicesPerGroup := make(map[string]int)
		morningsPerGroup := make(map[string]int)
		eveningsPerGroup := make(map[string]int)
		creatdAtPerGroup := make(map[string]string)
		for rows.Next() {
			var groupName string
			var count int
			var count_mornings int
			var count_evenings int
			var created_at string

			if err := rows.Scan(&groupName, &count, &created_at, &count_mornings, &count_evenings); err == nil {
				servicesPerGroup[groupName] = count
				morningsPerGroup[groupName] = count_mornings
				eveningsPerGroup[groupName] = count_evenings
				creatdAtPerGroup[groupName] = created_at
			}
		}

		stats["services_per_group"] = servicesPerGroup
		stats["mornings_per_group"] = morningsPerGroup
		stats["evenings_per_group"] = eveningsPerGroup
		stats["created_at_per_group"] = creatdAtPerGroup
	}

	// Holidays per group
	holidayRows, err := a.db.Query(
		`SELECT g.group_name, COUNT(ss.slot_id) as count 
		FROM groups g 
		LEFT JOIN service_slots ss ON g.group_id = ss.assigned_group_id 
		LEFT JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? AND sd.is_special = 1 
		GROUP BY g.group_id, g.group_name 
		ORDER BY count DESC`,
		quarter, year,
	)

	if err == nil {
		defer holidayRows.Close()

		holidaysPerGroup := make(map[string]int)
		for holidayRows.Next() {
			var groupName string
			var count int

			if err := holidayRows.Scan(&groupName, &count); err == nil {
				holidaysPerGroup[groupName] = count
			}
		}

		stats["holidays_per_group"] = holidaysPerGroup
	}

	return stats, nil
}

// ManuallyAssignSlot - Manually reassign a slot to a different group
func (a *App) ManuallyAssignSlot(c *gin.Context) {
	slotID := c.Param("slot_id")

	var req struct {
		GroupID string `json:"group_id" binding:"required"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	// Update the assignment
	_, err := a.db.Exec(
		"UPDATE service_slots SET assigned_group_id = ? WHERE slot_id = ?",
		req.GroupID, slotID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Get group name for response
	var groupName string
	a.db.QueryRow(
		"SELECT group_name FROM groups WHERE group_id = ?",
		req.GroupID,
	).Scan(&groupName)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": fmt.Sprintf("Assigned to %s", groupName),
	})
}

// ManuallyAssignSlot - Manually reassign a slot to a different group
func (a *App) ManuallySkipSlot(c *gin.Context) {
	var req struct {
		SlotID   string `json:"slot_id" binding:"required"`
		SkipSlot bool   `json:"skip"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	// Update the assignment
	_, err := a.db.Exec(
		"UPDATE service_slots SET skip_slot = ? WHERE slot_id = ?",
		req.SkipSlot, req.SlotID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if req.SkipSlot {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": fmt.Sprintf("Slot %s will be skipped", req.SlotID),
		})
	} else {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": fmt.Sprintf("Slot %s will NOT be skipped", req.SlotID),
		})
	}
}

type GroupInfo struct {
	ID                  string
	Name                string
	ServesSaturday      bool
	ServesSunday        bool
	ServesHoliday       bool
	QuarterServiceCount int
	ServiceCount        int
	MorningCount        int
	EveningCount        int
	HolidayCount        int
	LastSlot            int
}

func (g GroupInfo) String() string {
	return fmt.Sprintf("%s - %s\t QuarterServiceCount=%d\tServiceCount=%d\tLastSlot=%d\n", g.ID, g.Name, g.QuarterServiceCount, g.ServiceCount, g.LastSlot)
}

func GetGroupIdByName(groups []*GroupInfo, groupName string) string {
	for _, g := range groups {
		if g.Name == groupName {
			return g.ID
		}
	}
	return ""
}

// ScheduleQuarterFair - Core fair scheduling algorithm
func (a *App) ScheduleQuarterFair(quarter string, year int, fairness int, minimumMembers int) ([]string, error) {
	var problems []string
	yearStr := strconv.Itoa(year) // Convert year to string for SQL comparison

	// One transaction for the whole run: a failed run must not leave the
	// quarter half-assigned and the previous schedule deleted.
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Clear existing assignments for this quarter
	_, err = tx.Exec(
		`UPDATE service_slots SET assigned_group_id = NULL 
		WHERE service_day_id IN (
		 	SELECT service_day_id FROM service_days 
		 	WHERE quarter = ? AND strftime('%Y', service_date) = ? AND service_slots.skip_slot = FALSE
		)`,
		quarter, yearStr,
	)

	if err != nil {
		return nil, err
	}

	// Get all slots for the previous quarter
	prev_quarter, prev_year := getQuarterBefore(quarter, year)
	prev_slots_rows, err := a.db.Query(
		`SELECT ss.slot_id, ss.assigned_group_id, sd.service_date
		FROM service_slots ss 
		JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? 
		ORDER BY sd.service_date, CASE WHEN ss.slot_type = 'morning' THEN 0 ELSE 1 END`,
		prev_quarter, fmt.Sprintf("%d", prev_year),
	)

	if err != nil {
		return nil, err
	}
	defer prev_slots_rows.Close()

	var prev_slots []map[string]any

	for prev_slots_rows.Next() {
		var slotID, prev_assigned_group_id, service_date string
		if err := prev_slots_rows.Scan(&slotID, &prev_assigned_group_id, &service_date); err != nil {
			continue
		}

		prev_slots = append(prev_slots, map[string]any{
			"slot_id":                slotID,
			"service_date":           service_date,
			"prev_assigned_group_id": prev_assigned_group_id,
		})

		//fmt.Printf("Prev Slots: %s - %s\n", slotID, prev_assigned_group_id)
	}

	// Get all slots for this quarter - ORDER BY date, then morning (0) before evening (1)
	rows, err := a.db.Query(
		`SELECT ss.slot_id, ss.skip_slot, IFNULL(ss.assigned_group_id, "") ,ss.service_day_id, sd.service_date, sd.is_special, sd.day_name, ss.slot_type
		FROM service_slots ss 
		JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ? 
		ORDER BY sd.service_date, CASE WHEN ss.slot_type = 'morning' THEN 0 ELSE 1 END`,
		quarter, yearStr,
	)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var slots []map[string]any

	for rows.Next() {
		var slotID, serviceDayID, serviceDate, dayName, slotType, assignedGroupID string
		var skipSlot, isSpecial bool
		var skipSlotInt int

		if err := rows.Scan(&slotID, &skipSlotInt, &assignedGroupID, &serviceDayID, &serviceDate, &isSpecial, &dayName, &slotType); err != nil {
			log.Printf("Skipping slot select because %v\n", err)
			continue
		}

		if skipSlotInt == 0 {
			skipSlot = false
		} else {
			skipSlot = true
		}

		slots = append(slots, map[string]any{
			"slot_id":           slotID,
			"skip_slot":         skipSlot,
			"assigned_group_id": assignedGroupID,
			"service_day_id":    serviceDayID,
			"service_date":      serviceDate,
			"is_special":        isSpecial,
			"day_name":          dayName,
			"slot_type":         slotType,
		})
	}

	if len(slots) == 0 {
		problems = append(problems, "No slots found for this quarter")
		return problems, nil
	}

	// Get all groups with their constraints and current load
	groupRows, err := a.db.Query(
		`SELECT group_id, group_name, serves_saturday, serves_sunday, serves_holiday
		FROM groups 
		ORDER BY created_at`,
	)

	if err != nil {
		return nil, err
	}
	defer groupRows.Close()

	var groups []*GroupInfo
	groupMap := make(map[string]*GroupInfo)

	for groupRows.Next() {
		g := &GroupInfo{}

		if err := groupRows.Scan(&g.ID, &g.Name, &g.ServesSaturday, &g.ServesSunday, &g.ServesHoliday); err != nil {
			continue
		}

		// Initialize counts to 0 (will be updated as we assign slots)
		g.ServiceCount = 0
		g.QuarterServiceCount = 0
		g.MorningCount = 0
		g.EveningCount = 0
		g.HolidayCount = 0
		g.LastSlot = 0

		groups = append(groups, g)
		groupMap[g.ID] = g
	}

	if len(groups) == 0 {
		problems = append(problems, "No groups found")
		return problems, nil
	}

	prev_stats, err := a.getScheduleStatsInternal(prev_quarter, fmt.Sprintf("%d", prev_year))

	//fmt.Printf("%v %v: %v\n", fmt.Sprintf("%d", prev_year), prev_quarter, prev_stats)

	// Resort groups so that the last used one do not get choosen first
	num_of_groups := len(groups)

	if len(prev_slots) >= num_of_groups {
		last_prev_slots := prev_slots[len(prev_slots)-num_of_groups:]
		for i := range last_prev_slots {
			s := last_prev_slots[i]
			if groups[0].ID == s["prev_assigned_group_id"] {
				shiftEnd(groups, 0)
			}
		}
	}

	// Initialize counts from previous quarter once
	if services_per_group, ok := prev_stats["services_per_group"]; ok {
		for id, cnt := range services_per_group.(map[string]int) {
			if g, ok := groupMap[GetGroupIdByName(groups, id)]; ok {
				g.ServiceCount = cnt
			}
		}
	}
	if mornings_per_group, ok := prev_stats["mornings_per_group"]; ok {
		for id, cnt := range mornings_per_group.(map[string]int) {
			if g, ok := groupMap[GetGroupIdByName(groups, id)]; ok {
				g.MorningCount = cnt
			}
		}
	}
	if evenings_per_group, ok := prev_stats["evenings_per_group"]; ok {
		for id, cnt := range evenings_per_group.(map[string]int) {
			if g, ok := groupMap[GetGroupIdByName(groups, id)]; ok {
				g.EveningCount = cnt
			}
		}
	}

	// Assign slots using fair distribution
	for slot_count, slot := range slots {
		var problemsPerSlot []string
		skipSlot := slot["skip_slot"].(bool)

		slotID := slot["slot_id"].(string)

		serviceDate := slot["service_date"].(string)
		serviceDateShort := serviceDate[0:10]
		parsedDate, _ := time.Parse("2006-01-02", serviceDate)

		isSpecial := slot["is_special"].(bool)
		slotType := slot["slot_type"].(string) // morning or evening

		if skipSlot {
			aassignedGroup := groupMap[slot["assigned_group_id"].(string)]
			if aassignedGroup == nil {
				// A locked slot with no group (never assigned, or its group was
				// deleted). Unlock it instead of dereferencing nil.
				problems = append(problems, fmt.Sprintf("%s %s: locked slot had no group, unlocked", serviceDateShort, slotType))
				if _, err := tx.Exec("UPDATE service_slots SET skip_slot = 0 WHERE slot_id = ?", slotID); err != nil {
					return nil, err
				}
				continue
			}
			// Update the group's counts in memory
			aassignedGroup.ServiceCount++
			aassignedGroup.QuarterServiceCount++
			if isSpecial {
				aassignedGroup.HolidayCount++
			}
			if slotType == "morning" {
				aassignedGroup.MorningCount++
			}
			if slotType == "evening" {
				aassignedGroup.EveningCount++
			}
			aassignedGroup.LastSlot = slot_count + 1 // starting at 0 would confuse

			continue
		}

		// Find eligible groups
		var eligibleGroups []*GroupInfo
		var lastResortGroups []*GroupInfo

		for _, g := range groups {
			// Check if group can serve holidays
			if isSpecial && !g.ServesHoliday {
				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s does not serve holidays", serviceDateShort, slotType, g.Name))
				continue
			}

			// Check day of week
			dayOfWeek := parsedDate.Weekday()

			if dayOfWeek == time.Saturday && !g.ServesSaturday {
				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s does not serve saturdays", serviceDateShort, slotType, g.Name))
				continue
			}

			if dayOfWeek == time.Sunday && !g.ServesSunday {
				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s does not serve sundays", serviceDateShort, slotType, g.Name))
				continue
			}

			// Check member availability
			// DEFAULT: members are considered available unless they explicitly marked as unavailable
			// Count members who are NOT marked as unavailable for this slot
			var availableMembers int
			a.db.QueryRow(
				`SELECT COUNT(*) FROM members m
				WHERE m.group_id = ? AND m.member_id NOT IN (
				  SELECT DISTINCT ma.member_id FROM member_availability ma
				  WHERE ma.slot_id = ? AND ma.availability_status = 'unavailable'
				)`,
				g.ID, slotID,
			).Scan(&availableMembers)

			var membersTotal int
			a.db.QueryRow(
				`SELECT COUNT(*) FROM members m
				WHERE m.group_id = ?`,
				g.ID,
			).Scan(&membersTotal)

			if availableMembers == 0 {
				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s (%d/%d) no available members", serviceDateShort, slotType, g.Name, availableMembers, membersTotal))
				continue
			}

			var leaders int
			a.db.QueryRow(
				`SELECT COUNT(*) FROM members m
				WHERE m.group_id = ? AND m.is_leader`,
				g.ID,
			).Scan(&leaders)

			var availableLeaders int
			a.db.QueryRow(
				`SELECT COUNT(*) FROM members m
				WHERE m.group_id = ? AND m.is_leader AND m.member_id NOT IN (
				  SELECT DISTINCT ma.member_id FROM member_availability ma
				  WHERE ma.slot_id = ? AND ma.availability_status = 'unavailable'
				)`,
				g.ID, slotID,
			).Scan(&availableLeaders)

			if leaders != availableLeaders {
				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s (%d/%d) leaders available", serviceDateShort, slotType, g.Name, availableLeaders, leaders))
				rows, err := a.db.Query(
					`SELECT m.member_name FROM members m
					WHERE m.group_id = ? AND m.is_leader AND m.member_id IN (
						SELECT DISTINCT ma.member_id FROM member_availability ma
						WHERE ma.slot_id = ? AND ma.availability_status = 'unavailable'
						)`,
					g.ID, slotID,
				)
				if err != nil {
					log.Printf("Could not query unavailable leaders %v\n", err)
					continue
				}
				defer rows.Close()

				var unavailableLeaders []string
				for rows.Next() {
					var unavailableLeader string
					if err := rows.Scan(&unavailableLeader); err != nil {
						log.Printf("Could not scan unavailable leaders %v\n", err)
						continue
					}
					unavailableLeaders = append(unavailableLeaders, unavailableLeader)
				}

				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s missing leaders: [%s]", serviceDateShort, slotType, g.Name, strings.Join(unavailableLeaders, ";")))

				continue
			}

			if membersTotal != availableMembers {
				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s (%d/%d) members available", serviceDateShort, slotType, g.Name, availableMembers, membersTotal))

				rows, err := a.db.Query(
					`SELECT m.member_name FROM members m
					WHERE m.group_id = ? AND m.member_id IN (
						SELECT DISTINCT ma.member_id FROM member_availability ma
						WHERE ma.slot_id = ? AND ma.availability_status = 'unavailable'
						)`,
					g.ID, slotID,
				)
				if err != nil {
					log.Printf("Could not query unavailable members %v\n", err)
					continue
				}
				defer rows.Close()

				var unavailableMembers []string
				for rows.Next() {
					var unavailableMember string
					if err := rows.Scan(&unavailableMember); err != nil {
						log.Printf("Could not scan unavailable members %v\n", err)
						continue
					}
					unavailableMembers = append(unavailableMembers, unavailableMember)
				}

				problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s missing: [%s]", serviceDateShort, slotType, g.Name, strings.Join(unavailableMembers, ";")))

				// if there are at least 2 members available -> make it eligeble
				if availableMembers >= minimumMembers {
					eligibleGroups = append(eligibleGroups, g)
				} else {
					lastResortGroups = append(lastResortGroups, g)
				}
				continue
			}

			eligibleGroups = append(eligibleGroups, g)
		}

		groupSorter := func(groups []*GroupInfo) func(i, j int) bool {
			return func(i, j int) bool {
				score := func(g *GroupInfo) float64 {
					// Bigger LastSlot means more recent assignment, which is worse.
					// Smaller score is better.
					score := 0.0

					// Main fairness inside the quarter
					score += float64(g.QuarterServiceCount) * 100.0

					// Overall fairness across quarters
					score += float64(g.ServiceCount) * 30.0

					// Prefer groups that have not been used recently
					if g.LastSlot > 0 {
						distance := slot_count + 1 - g.LastSlot // bigger distance = better
						score -= float64(distance) * float64(fairness)
					}

					// Only relevant for holidays/special services
					if isSpecial {
						score += float64(g.HolidayCount) * 15.0
					}

					return score
				}

				si := score(groups[i])
				sj := score(groups[j])

				if si == sj {
					return groups[i].Name < groups[j].Name
				}

				return si < sj
			}
		}

		sort.Slice(eligibleGroups, groupSorter(eligibleGroups))
		sort.Slice(lastResortGroups, groupSorter(lastResortGroups))

		// fmt.Printf("Slot %s %s eligible:\n", serviceDateShort, slotType)
		// for _, g := range eligibleGroups {
		// 	fmt.Printf("  %s: QS=%d S=%d lastSlot=%v\n",
		// 		g.Name, g.QuarterServiceCount, g.ServiceCount, g.LastSlot)
		// }
		// for _, g := range lastResortGroups {
		// 	fmt.Printf("  %s: QS=%d S=%d lastSlot=%v(last resort)\n",
		// 		g.Name, g.QuarterServiceCount, g.ServiceCount, g.LastSlot)
		// }

		if len(eligibleGroups) == 0 && len(lastResortGroups) == 0 {
			problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: No eligible or last resort groups", serviceDateShort, slotType))
			// TODO: this is kinda hacky, we should have some way of representing a unsassigned slot
			if _, err := tx.Exec("UPDATE service_slots SET assigned_group_id = NULL, problems = ? WHERE slot_id = ?", strings.Join(problemsPerSlot, ";"), slotID); err != nil {
				return nil, err
			}
			continue
		}

		var assignedGroup *GroupInfo

		// Assign to least-loaded group
		if len(eligibleGroups) == 0 {
			assignedGroup = lastResortGroups[0]
			problemsPerSlot = append(problemsPerSlot, fmt.Sprintf("%s %s: %s choosen as last resort - at least one member not available", serviceDateShort, slotType, assignedGroup.Name))
		} else {
			assignedGroup = eligibleGroups[0]
		}
		_, err = tx.Exec(
			"UPDATE service_slots SET assigned_group_id = ?, problems = ? WHERE slot_id = ?", // also delete any problems
			assignedGroup.ID, strings.Join(problemsPerSlot, ";"), slotID,
		)
		if err != nil {
			return nil, err
		}

		// Update the group's counts in memory
		assignedGroup.ServiceCount++
		assignedGroup.QuarterServiceCount++
		if isSpecial {
			assignedGroup.HolidayCount++
		}
		if slotType == "morning" {
			assignedGroup.MorningCount++
		}
		if slotType == "evening" {
			assignedGroup.EveningCount++
		}
		assignedGroup.LastSlot = slot_count + 1 // starting at 0 would confuse

		problems = append(problems, problemsPerSlot...)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return problems, nil
}

func getQuarterBefore(currentQuarter string, year int) (string, int) {
	prev_year := year

	prev_quar_int, err := strconv.Atoi(strings.Split(currentQuarter, "Q")[1])

	if err != nil {
		panic("This was not the correct quarter format (e.g. Q1, Q2, Q3, Q4)")
	}

	prev_quar_int = (prev_quar_int+2)%4 + 1

	if currentQuarter == "Q1" {
		prev_year = year - 1
	}

	return fmt.Sprintf("Q%d", prev_quar_int), prev_year
}
