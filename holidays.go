package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// HolidayAPIResponse from api-feiertage.de
type HolidayAPIResponse struct {
	Status    string    `json:"status"`
	Feiertage []Holiday `json:"feiertage"`
}

type Holiday struct {
	Date   string `json:"date"`
	Name   string `json:"fname"`
	Saxony string `json:"sn"` // "1" if applicable to Saxony
}

// FetchSaxonyHolidays fetches holidays from the API for given years
func FetchSaxonyHolidays(years []int) (map[string]string, error) {
	holidays := make(map[string]string)
	client := &http.Client{Timeout: 10 * time.Second}

	for _, year := range years {
		url := fmt.Sprintf("https://get.api-feiertage.de/?years=%d&states=sn", year)

		resp, err := client.Get(url)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch holidays for year %d: %v", year, err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("failed to read response for year %d: %v", year, err)
		}

		var apiResp HolidayAPIResponse
		err = json.Unmarshal(body, &apiResp)
		if err != nil {
			return nil, fmt.Errorf("failed to parse JSON for year %d: %v", year, err)
		}

		if apiResp.Status != "success" {
			return nil, fmt.Errorf("API returned non-success status for year %d", year)
		}

		// Only add holidays that apply to Saxony
		for _, holiday := range apiResp.Feiertage {
			if holiday.Saxony == "1" {
				holidays[holiday.Date] = holiday.Name
			}
		}

		// We cound those as holidays for our purposes
		holidays[fmt.Sprintf("%d-12-24", year)] = "Heiligabend"
		holidays[fmt.Sprintf("%d-12-31", year)] = "Silvester"

		// Even more "holidays" since a lot of people are away over "long weekends"
		long_weekend_holidays := [2]string{"Pfingstmontag", "Ostermontag"}

		for _, holidayName := range long_weekend_holidays {
			// Get date for holiday
			for hDate, hName := range holidays {
				if holidayName == hName {
					// Saturday counts as holiday
					d, _ := time.Parse(time.DateOnly, hDate)
					new_d := d.AddDate(0, 0, -2).Format(time.DateOnly)
					holidays[new_d] = "langes Wochenende"
				}
			}
		}
	}

	return holidays, nil
}

// Initialize holidays from API on startup
func (a *App) InitializeHolidays() error {
	currentYear := time.Now().Year()
	years := []int{currentYear, currentYear + 1, currentYear + 2}

	holidays, err := FetchSaxonyHolidays(years)
	if err != nil {
		// Fall back to hardcoded holidays if API fails
		fmt.Printf("Warning: Failed to fetch holidays from API, using fallback: %v\n", err)
		a.holidays = fallbackSaxonyHolidays()
		return nil
	}

	a.holidays = holidays
	fmt.Printf("Successfully loaded %d holidays from API\n", len(holidays))
	return nil
}

// Fallback holidays if API is unavailable.
// shortcut: only covers 2024-2026; the API is the source of truth.
func fallbackSaxonyHolidays() map[string]string {
	return map[string]string{
		"2024-01-01": "Neujahr",
		"2024-02-12": "Rosenmontag",
		"2024-02-13": "Faschingdienstag",
		"2024-02-14": "Aschermittwoch",
		"2024-03-29": "Karfreitag",
		"2024-03-31": "Ostersonntag",
		"2024-04-01": "Ostermontag",
		"2024-05-01": "Tag der Arbeit",
		"2024-05-09": "Christi Himmelfahrt",
		"2024-05-19": "Pfingstsonntag",
		"2024-05-20": "Pfingstmontag",
		"2024-05-30": "Fronleichnam",
		"2024-10-03": "Tag der deutschen Einheit",
		"2024-10-31": "Reformationstag",
		"2024-11-01": "Allerheiligen",
		"2024-11-20": "Buß- und Bettag",
		"2024-12-25": "1. Weihnachtstag",
		"2024-12-26": "2. Weihnachtstag",
		"2024-12-31": "Silvester",
		"2025-01-01": "Neujahr",
		"2025-02-03": "Rosenmontag",
		"2025-02-04": "Faschingdienstag",
		"2025-02-05": "Aschermittwoch",
		"2025-04-18": "Karfreitag",
		"2025-04-20": "Ostersonntag",
		"2025-04-21": "Ostermontag",
		"2025-05-01": "Tag der Arbeit",
		"2025-05-29": "Christi Himmelfahrt",
		"2025-06-08": "Pfingstsonntag",
		"2025-06-09": "Pfingstmontag",
		"2025-06-19": "Fronleichnam",
		"2025-10-03": "Tag der deutschen Einheit",
		"2025-10-31": "Reformationstag",
		"2025-11-01": "Allerheiligen",
		"2025-11-19": "Buß- und Bettag",
		"2025-12-25": "1. Weihnachtstag",
		"2025-12-26": "2. Weihnachtstag",
		"2025-12-31": "Silvester",
		"2026-01-01": "Neujahr",
		"2026-04-03": "Karfreitag",
		"2026-04-05": "Ostersonntag",
		"2026-04-06": "Ostermontag",
		"2026-05-01": "Tag der Arbeit",
		"2026-05-14": "Christi Himmelfahrt",
		"2026-05-24": "Pfingstsonntag",
		"2026-05-25": "Pfingstmontag",
		"2026-06-04": "Fronleichnam",
		"2026-10-03": "Tag der deutschen Einheit",
		"2026-10-31": "Reformationstag",
		"2026-11-01": "Allerheiligen",
		"2026-11-18": "Buß- und Bettag",
		"2026-12-25": "1. Weihnachtstag",
		"2026-12-26": "2. Weihnachtstag",
		"2026-12-31": "Silvester",
	}
}
