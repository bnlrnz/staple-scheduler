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

	for d := startDate; d.Before(endDate.AddDate(0, 0, 1)); d = d.AddDate(0, 0, 1) {
		isHoliday, holidayName := a.checkIfHoliday(d)

		dayOfWeek := d.Weekday()
		var dayName string

		quarter := getQuarter(d)
		dateStr := d.Format("2006-01-02")

		dayName = dayOfWeek.String()

		if dayOfWeek != time.Saturday && dayOfWeek != time.Sunday && !isHoliday {
			continue
		}

		serviceDayID := fmt.Sprintf("%s-%s", dateStr, dayName)

		// Check if already exists
		var exists int
		a.db.QueryRow("SELECT COUNT(*) FROM service_days WHERE service_date = ?", dateStr).Scan(&exists)
		if exists > 0 {
			continue
		}

		_, err := a.db.Exec(
			`INSERT INTO service_days (service_day_id, service_date, day_name, quarter, is_special, special_name) 
			 VALUES (?, ?, ?, ?, ?, ?)`,
			serviceDayID, dateStr, dayName, quarter, isHoliday, holidayName,
		)

		if err != nil {
			return err
		}

		// Create morning and evening slots
		slotTypes := []string{"morning", "evening"}
		for _, slotType := range slotTypes {

			// no saturday mornings!
			if dayOfWeek == time.Saturday && slotType == "morning" {
				continue
			}

			slotID := fmt.Sprintf("%s-%s", serviceDayID, slotType)
			slotName := fmt.Sprintf("%s %s %s", dayName, slotType, dateStr)

			_, err := a.db.Exec(
				`INSERT INTO service_slots (slot_id, service_day_id, slot_type, slot_name) 
				 VALUES (?, ?, ?, ?)`,
				slotID, serviceDayID, slotType, slotName,
			)

			if err != nil {
				return err
			}
		}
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

// Check Christmas/New Year constraint
func (a *App) ValidateChristmasNewYearConstraint(groupID string) error {
	// Check if group has both Christmas and New Year assignments
	var count int

	err := a.db.QueryRow(
		`SELECT COUNT(DISTINCT sd.special_name) FROM service_slots ss 
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		 WHERE ss.assigned_group_id = ? 
		 AND sd.special_name IN ('Christmas Day', 'Boxing Day', 'New Years Eve')`,
		groupID,
	).Scan(&count)

	if err != nil {
		count = 1
		return nil
	}

	// Group has both - this violates constraint
	if count > 1 {
		return fmt.Errorf("group %s serves both Christmas and New Year", groupID)
	}

	return nil
}
