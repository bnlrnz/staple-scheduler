package main

import (
	"fmt"
	"time"
)

// Helper function to check if a date is a weekend or holiday
func (a *App) checkIfHoliday(date time.Time) (bool, string) {
	dateStr := date.Format("2006-01-02")

	if holiday, ok := a.holidays[dateStr]; ok {
		return true, holiday
	}

	return false, ""
}

// Generate all service days for a given year
func (a *App) GenerateServiceDays(year int) error {
	startDate := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	endDate := time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)

	var serviceSlots []map[string]string

	for d := startDate; d.Before(endDate.AddDate(0, 0, 1)); d = d.AddDate(0, 0, 1) {
		isHoliday, holidayName := a.checkIfHoliday(d)
		if !isHoliday {
			continue
		}

		dayOfWeek := d.Weekday()
		var dayName string
		quarter := getQuarter(d)
		dateStr := d.Format("2006-01-02")

		dayName = dayOfWeek.String()

		// Skip weekday holidays (only include Saturday, Sunday, and specific holidays)
		if dayOfWeek != time.Saturday && dayOfWeek != time.Sunday {
			// Only include if it's a major holiday
			if holidayName == "" {
				continue
			}
		}

		serviceDayID := fmt.Sprintf("%s-%s", dateStr, dayName)

		// Check if already exists
		var exists int
		a.db.QueryRow(`SELECT COUNT(*) FROM service_days WHERE service_date = ?`, dateStr).Scan(&exists)
		if exists > 0 {
			continue
		}

		_, err := a.db.Exec(`
			INSERT INTO service_days (service_day_id, service_date, day_name, quarter, is_special, special_name)
			VALUES (?, ?, ?, ?, ?, ?)
		`, serviceDayID, dateStr, dayName, quarter, holidayName != "", holidayName)

		if err != nil {
			return err
		}

		// Create morning and evening slots
		slotTypes := []string{"morning", "evening"}
		for _, slotType := range slotTypes {
			slotID := fmt.Sprintf("%s-%s", serviceDayID, slotType)
			slotName := fmt.Sprintf("%s %s (%s)", dayName, slotType, dateStr)

			_, err := a.db.Exec(`
				INSERT INTO service_slots (slot_id, service_day_id, slot_type, slot_name)
				VALUES (?, ?, ?, ?)
			`, slotID, serviceDayID, slotType, slotName)

			if err != nil {
				return err
			}
		}

		serviceSlots = append(serviceSlots, map[string]string{
			"date": dateStr,
			"day":  dayName,
		})
	}

	return nil
}

// Get quarter from date
func getQuarter(d time.Time) string {
	month := d.Month()
	switch {
	case month <= 3:
		return "Q1"
	case month <= 6:
		return "Q2"
	case month <= 9:
		return "Q3"
	default:
		return "Q4"
	}
}

// Scheduling algorithm - distribute groups evenly
type ScheduleResult struct {
	SlotID    string
	GroupID   string
	GroupName string
}

// Heuristic scheduling algorithm
func (a *App) ScheduleQuarter(quarter string) error {
	// Get all available slots for quarter
	rows, err := a.db.Query(`
		SELECT ss.slot_id, sd.service_date, sd.is_special
		FROM service_slots ss
		JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		WHERE sd.quarter = ? AND ss.assigned_group_id IS NULL
		ORDER BY sd.service_date, ss.slot_type
	`, quarter)
	if err != nil {
		return err
	}
	defer rows.Close()

	var slots []map[string]interface{}
	for rows.Next() {
		var slotID, serviceDate string
		var isSpecial bool
		if err := rows.Scan(&slotID, &serviceDate, &isSpecial); err != nil {
			continue
		}
		slots = append(slots, map[string]interface{}{
			"slot_id": slotID,
			"date":    serviceDate,
			"special": isSpecial,
		})
	}

	// Get all groups
	groupRows, err := a.db.Query(`
		SELECT group_id, group_name, serves_saturday, serves_sunday, serves_holiday
		FROM groups ORDER BY group_name
	`)
	if err != nil {
		return err
	}
	defer groupRows.Close()

	type GroupInfo struct {
		ID              string
		Name            string
		ServesSaturday  bool
		ServesSunday    bool
		ServesHoliday   bool
		ServiceCount    int
		HolidayCount    int
		LastServiceDate time.Time
	}

	var groups []GroupInfo
	groupMap := make(map[string]*GroupInfo)

	for groupRows.Next() {
		var g GroupInfo
		if err := groupRows.Scan(&g.ID, &g.Name, &g.ServesSaturday, &g.ServesSunday, &g.ServesHoliday); err != nil {
			continue
		}
		groups = append(groups, g)
		groupMap[g.ID] = &g
	}

	// Simple round-robin scheduling with constraints
	groupIndex := 0
	for _, slot := range slots {
		slotID := slot["slot_id"].(string)
		serviceDate := slot["date"].(string)
		isSpecial := slot["special"].(bool)

		// Find next valid group
		assigned := false
		for i := 0; i < len(groups); i++ {
			currentIndex := (groupIndex + i) % len(groups)
			group := &groups[currentIndex]

			// Check if group can serve this slot
			if isSpecial && !group.ServesHoliday {
				continue
			}

			// Check day-of-week constraints
			parsedDate, _ := time.Parse("2006-01-02", serviceDate)
			dayOfWeek := parsedDate.Weekday()

			if dayOfWeek == time.Saturday && !group.ServesSaturday {
				continue
			}
			if dayOfWeek == time.Sunday && !group.ServesSunday {
				continue
			}

			// Assign to this group
			_, err := a.db.Exec(
				`UPDATE service_slots SET assigned_group_id = ? WHERE slot_id = ?`,
				group.ID, slotID,
			)

			if err == nil {
				group.ServiceCount++
				group.LastServiceDate, _ = time.Parse("2006-01-02", serviceDate)
				groupIndex = (currentIndex + 1) % len(groups)
				assigned = true
				break
			}
		}

		if !assigned {
			fmt.Printf("Warning: Could not assign group for slot %s\n", slotID)
		}
	}

	// Mark quarter as scheduled
	_, err = a.db.Exec(`
		UPDATE scheduling_deadlines SET is_completed = 1
		WHERE quarter = ?
	`, quarter)

	return err
}

// Get scheduling statistics
func (a *App) GetScheduleStats(quarter string) (map[string]interface{}, error) {
	stats := make(map[string]interface{})

	// Services per group
	rows, err := a.db.Query(`
		SELECT g.group_id, g.group_name, COUNT(ss.slot_id) as service_count
		FROM groups g
		LEFT JOIN service_slots ss ON g.group_id = ss.assigned_group_id
		LEFT JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		WHERE sd.quarter = ? OR sd.quarter IS NULL
		GROUP BY g.group_id, g.group_name
		ORDER BY service_count DESC
	`, quarter)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var serviceStats []map[string]interface{}
	for rows.Next() {
		var groupID, groupName string
		var serviceCount int
		if err := rows.Scan(&groupID, &groupName, &serviceCount); err != nil {
			continue
		}
		serviceStats = append(serviceStats, map[string]interface{}{
			"group_id":       groupID,
			"group_name":     groupName,
			"service_count": serviceCount,
		})
	}

	stats["services_per_group"] = serviceStats

	// Holiday services per group
	holidayRows, err := a.db.Query(`
		SELECT g.group_id, g.group_name, COUNT(ss.slot_id) as holiday_count
		FROM groups g
		LEFT JOIN service_slots ss ON g.group_id = ss.assigned_group_id
		LEFT JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		WHERE sd.is_special = 1 AND sd.quarter = ?
		GROUP BY g.group_id, g.group_name
		ORDER BY holiday_count DESC
	`, quarter)

	if err != nil {
		return nil, err
	}
	defer holidayRows.Close()

	var holidayStats []map[string]interface{}
	for holidayRows.Next() {
		var groupID, groupName string
		var holidayCount int
		if err := holidayRows.Scan(&groupID, &groupName, &holidayCount); err != nil {
			continue
		}
		holidayStats = append(holidayStats, map[string]interface{}{
			"group_id":       groupID,
			"group_name":     groupName,
			"holiday_count": holidayCount,
		})
	}

	stats["holidays_per_group"] = holidayStats

	return stats, nil
}

// Check Christmas/New Year constraint
func (a *App) ValidateChristmasNewYearConstraint(groupID string) error {
	// Check if group has both Christmas and New Year assignments
	var count int
	err := a.db.QueryRow(`
		SELECT COUNT(DISTINCT sd.special_name)
		FROM service_slots ss
		JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		WHERE ss.assigned_group_id = ? AND sd.special_name IN ('Christmas Day', 'Boxing Day', 'New Year''s Eve')
	`, groupID).Scan(&count)

	if err != nil || count <= 1 {
		return nil
	}

	// Group has both - this violates constraint
	return fmt.Errorf("group %s serves both Christmas and New Year", groupID)
}
