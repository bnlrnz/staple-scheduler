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
// shortcut: hardcoded through 2029; the API is the source of truth.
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
		"2027-01-01": "Neujahr",
		"2027-03-26": "Karfreitag",
		"2027-03-27": "langes Wochenende",
		"2027-03-28": "Ostersonntag",
		"2027-03-29": "Ostermontag",
		"2027-05-01": "Tag der Arbeit",
		"2027-05-06": "Christi Himmelfahrt",
		"2027-05-15": "langes Wochenende",
		"2027-05-16": "Pfingstsonntag",
		"2027-05-17": "Pfingstmontag",
		"2027-05-27": "Fronleichnam",
		"2027-10-03": "Tag der deutschen Einheit",
		"2027-10-31": "Reformationstag",
		"2027-11-01": "Allerheiligen",
		"2027-11-17": "Buß- und Bettag",
		"2027-12-24": "Heiligabend",
		"2027-12-25": "1. Weihnachtstag",
		"2027-12-26": "2. Weihnachtstag",
		"2027-12-31": "Silvester",
		"2028-01-01": "Neujahr",
		"2028-04-14": "Karfreitag",
		"2028-04-15": "langes Wochenende",
		"2028-04-16": "Ostersonntag",
		"2028-04-17": "Ostermontag",
		"2028-05-01": "Tag der Arbeit",
		"2028-05-25": "Christi Himmelfahrt",
		"2028-06-03": "langes Wochenende",
		"2028-06-04": "Pfingstsonntag",
		"2028-06-05": "Pfingstmontag",
		"2028-06-15": "Fronleichnam",
		"2028-10-03": "Tag der deutschen Einheit",
		"2028-10-31": "Reformationstag",
		"2028-11-01": "Allerheiligen",
		"2028-11-22": "Buß- und Bettag",
		"2028-12-24": "Heiligabend",
		"2028-12-25": "1. Weihnachtstag",
		"2028-12-26": "2. Weihnachtstag",
		"2028-12-31": "Silvester",
		"2029-01-01": "Neujahr",
		"2029-03-30": "Karfreitag",
		"2029-03-31": "langes Wochenende",
		"2029-04-01": "Ostersonntag",
		"2029-04-02": "Ostermontag",
		"2029-05-01": "Tag der Arbeit",
		"2029-05-10": "Christi Himmelfahrt",
		"2029-05-19": "langes Wochenende",
		"2029-05-20": "Pfingstsonntag",
		"2029-05-21": "Pfingstmontag",
		"2029-05-31": "Fronleichnam",
		"2029-10-03": "Tag der deutschen Einheit",
		"2029-10-31": "Reformationstag",
		"2029-11-01": "Allerheiligen",
		"2029-11-21": "Buß- und Bettag",
		"2029-12-24": "Heiligabend",
		"2029-12-25": "1. Weihnachtstag",
		"2029-12-26": "2. Weihnachtstag",
		"2029-12-31": "Silvester",
	}
}
