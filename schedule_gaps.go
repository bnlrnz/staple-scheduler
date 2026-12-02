package main

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

type gapService struct {
	Date      string `json:"date"`
	SlotType  string `json:"slot_type"`
	InQuarter bool   `json:"in_quarter"`
	Role      string `json:"role"`
	GapDays   *int   `json:"gap_days,omitempty"`
}

type groupGapSummary struct {
	GroupID                 string       `json:"group_id"`
	GroupName               string       `json:"group_name"`
	ServiceCount            int          `json:"service_count"`
	Previous                *gapService  `json:"previous,omitempty"`
	Next                    *gapService  `json:"next,omitempty"`
	Services                []gapService `json:"services"`
	MinGapDays              *int         `json:"min_gap_days,omitempty"`
	MaxGapDays              *int         `json:"max_gap_days,omitempty"`
	SameWeekendCount        int          `json:"same_weekend_count"`
	ConsecutiveWeekendCount int          `json:"consecutive_weekend_count"`
	Warnings                []string     `json:"warnings"`
}

type scheduleGapsResponse struct {
	Quarter       string            `json:"quarter"`
	Year          int               `json:"year"`
	QuarterStart  string            `json:"quarter_start"`
	QuarterEnd    string            `json:"quarter_end"`
	TargetGapDays float64           `json:"target_gap_days"`
	Groups        []groupGapSummary `json:"groups"`
}

// GetScheduleGaps returns the service timeline per group around a quarter.
func (a *App) GetScheduleGaps(c *gin.Context) {
	quarter := c.Param("quarter")
	year, err := strconv.Atoi(c.Param("year"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid year"})
		return
	}

	start, end, err := getQuarterRange(quarter, year)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	a.GenerateServiceDaysIfNotExist(year)

	groupRows, err := a.db.Query(
		`SELECT group_id, group_name FROM groups ORDER BY created_at, group_name`,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer groupRows.Close()

	groupNames := make(map[string]string)
	var groupOrder []string
	for groupRows.Next() {
		var groupID, groupName string
		if err := groupRows.Scan(&groupID, &groupName); err != nil {
			continue
		}
		groupNames[groupID] = groupName
		groupOrder = append(groupOrder, groupID)
	}
	if err := groupRows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	serviceRows, err := a.db.Query(
		`SELECT ss.assigned_group_id, sd.service_date, ss.slot_type
		 FROM service_slots ss
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		 WHERE ss.assigned_group_id IS NOT NULL AND ss.assigned_group_id <> ''
		 ORDER BY sd.service_date, CASE WHEN ss.slot_type = 'morning' THEN 0 ELSE 1 END`,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defer serviceRows.Close()

	servicesByGroup := make(map[string][]gapService)
	for serviceRows.Next() {
		var groupID, serviceDate, slotType string
		if err := serviceRows.Scan(&groupID, &serviceDate, &slotType); err != nil {
			continue
		}
		date, dateString := parseServiceDate(serviceDate)
		if date.IsZero() {
			continue
		}
		servicesByGroup[groupID] = append(servicesByGroup[groupID], gapService{
			Date:      dateString,
			SlotType:  slotType,
			InQuarter: !date.Before(start) && !date.After(end),
			Role:      "service",
		})
	}
	if err := serviceRows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var totalSlots int
	a.db.QueryRow(
		`SELECT COUNT(*)
		 FROM service_slots ss
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id
		 WHERE sd.quarter = ? AND strftime('%Y', sd.service_date) = ?`,
		quarter, strconv.Itoa(year),
	).Scan(&totalSlots)

	targetGap := 21.0
	if len(groupOrder) > 0 && totalSlots > 0 {
		quarterDays := end.Sub(start).Hours()/24 + 1
		expected := float64(totalSlots) / float64(len(groupOrder))
		if expected < 1 {
			expected = 1
		}
		targetGap = quarterDays / expected
	}

	response := scheduleGapsResponse{
		Quarter:       quarter,
		Year:          year,
		QuarterStart:  start.Format("2006-01-02"),
		QuarterEnd:    end.Format("2006-01-02"),
		TargetGapDays: targetGap,
		Groups:        make([]groupGapSummary, 0, len(groupOrder)),
	}

	for _, groupID := range groupOrder {
		groupServices := servicesByGroup[groupID]
		sort.SliceStable(groupServices, func(i, j int) bool {
			if groupServices[i].Date != groupServices[j].Date {
				return groupServices[i].Date < groupServices[j].Date
			}
			if groupServices[i].SlotType == groupServices[j].SlotType {
				return false
			}
			return groupServices[i].SlotType == "morning"
		})

		summary := groupGapSummary{
			GroupID:   groupID,
			GroupName: groupNames[groupID],
			Services:  make([]gapService, 0),
			Warnings:  make([]string, 0),
		}

		var previous *gapService
		var next *gapService
		for index := range groupServices {
			service := &groupServices[index]
			date, _ := time.Parse("2006-01-02", service.Date)

			switch {
			case date.Before(start):
				previous = service
			case date.After(end):
				if next == nil {
					next = service
				}
			default:
				summary.Services = append(summary.Services, *service)
			}
		}

		summary.ServiceCount = len(summary.Services)
		if previous != nil {
			copy := *previous
			copy.Role = "previous"
			copy.InQuarter = false
			copy.GapDays = nil
			summary.Previous = &copy
		}
		if next != nil {
			copy := *next
			copy.Role = "next"
			copy.InQuarter = false
			copy.GapDays = nil
			summary.Next = &copy
		}

		// Build the timeline (previous → services in quarter → next) and derive
		// gap values, min/max and warning counts from it.
		timeline := make([]*gapService, 0, len(summary.Services)+2)
		if summary.Previous != nil {
			timeline = append(timeline, summary.Previous)
		}
		for index := range summary.Services {
			timeline = append(timeline, &summary.Services[index])
		}
		if summary.Next != nil {
			timeline = append(timeline, summary.Next)
		}

		var minGap, maxGap *int
		for index := 1; index < len(timeline); index++ {
			previousDate, err := time.Parse("2006-01-02", timeline[index-1].Date)
			if err != nil {
				continue
			}
			currentDate, err := time.Parse("2006-01-02", timeline[index].Date)
			if err != nil {
				continue
			}

			gap := int(currentDate.Sub(previousDate).Hours() / 24)
			if gap < 0 {
				gap = -gap
			}
			timeline[index].GapDays = &gap

			if minGap == nil || gap < *minGap {
				value := gap
				minGap = &value
			}
			if maxGap == nil || gap > *maxGap {
				value := gap
				maxGap = &value
			}

			previousWeek := weekKeyForDate(previousDate)
			currentWeek := weekKeyForDate(currentDate)
			if previousWeek == currentWeek {
				summary.SameWeekendCount++
			} else if gap < 14 {
				summary.ConsecutiveWeekendCount++
			}
		}

		summary.MinGapDays = minGap
		summary.MaxGapDays = maxGap
		if summary.SameWeekendCount > 0 {
			summary.Warnings = append(summary.Warnings, "same weekend")
		}
		if summary.ConsecutiveWeekendCount > 0 {
			summary.Warnings = append(summary.Warnings, "consecutive weekends")
		}

		response.Groups = append(response.Groups, summary)
	}

	c.JSON(http.StatusOK, response)
}
