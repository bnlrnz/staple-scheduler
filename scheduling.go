package main

import (
	"fmt"
	"log"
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

func (a *App) GenerateServiceDaysIfNotExist(year int) error {
	var existingDays int
	a.db.QueryRow(
		`SELECT COUNT(*) FROM service_days WHERE strftime('%Y', service_date) = ?`,
		year,
	).Scan(&existingDays)

	if existingDays == 0 {
		if err := a.GenerateServiceDays(year); err != nil {
			log.Printf("Warning: Could not generate service days for %d: %v", year, err)
			return err
		}
	}
	return nil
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

			// no saturday mornings; unless it's a holiday
			if dayOfWeek == time.Saturday && slotType == "morning" && !isHoliday {
				continue
			}

			// no evening service on Heiligabend
			if holidayName == "Heiligabend" && slotType == "evening" {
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
