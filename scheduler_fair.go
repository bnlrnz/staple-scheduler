package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"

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
			memRows, err := a.db.Query(
				`SELECT member_name FROM members WHERE group_id = ?`,
				groupID.String,
			)
			if err == nil {
				for memRows.Next() {
					var name string
					if err := memRows.Scan(&name); err == nil {
						members = append(members, name)
					}
				}
				memRows.Close()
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

	var groupName string
	if err := a.db.QueryRow(
		"SELECT group_name FROM groups WHERE group_id = ?",
		req.GroupID,
	).Scan(&groupName); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown group"})
		return
	}

	// Update the assignment
	res, err := a.db.Exec(
		"UPDATE service_slots SET assigned_group_id = ? WHERE slot_id = ?",
		req.GroupID, slotID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to assign slot"})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Unknown slot"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": fmt.Sprintf("Assigned to %s", groupName),
	})
}

// ManuallySkipSlot - lock or unlock a slot for manual assignment
func (a *App) ManuallySkipSlot(c *gin.Context) {
	slotID := c.Param("slot_id")
	if slotID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Missing slot id"})
		return
	}

	var req struct {
		SkipSlot bool `json:"skip"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	_, err := a.db.Exec(
		"UPDATE service_slots SET skip_slot = ? WHERE slot_id = ?",
		req.SkipSlot, slotID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update slot"})
		return
	}

	if req.SkipSlot {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": fmt.Sprintf("Slot %s will be skipped", slotID),
		})
	} else {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": fmt.Sprintf("Slot %s will NOT be skipped", slotID),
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

	// Populated by the scheduler from the members table.
	TotalMembers int
	LeaderCount  int
	RecentCount  int
	TargetCount  int
}

func GetGroupIdByName(groups []*GroupInfo, groupName string) string {
	for _, g := range groups {
		if g.Name == groupName {
			return g.ID
		}
	}
	return ""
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
