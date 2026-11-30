package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"os"
	"staple-scheduler/auth"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
)

// Models

type Group struct {
	GroupID        string `json:"group_id"`
	GroupName      string `json:"group_name"`
	ServesSaturday bool   `json:"serves_saturday"`
	ServesSunday   bool   `json:"serves_sunday"`
	ServesHoliday  bool   `json:"serves_holiday"`
	LeaderID       string `json:"leader_id,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

type Member struct {
	MemberID   string `json:"member_id"`
	MemberName string `json:"member_name"`
	GroupID    string `json:"group_id"`
	Nonce      string `json:"nonce"`
	IsLeader   bool   `json:"is_leader"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

type ServiceDay struct {
	ServiceDayID string `json:"service_day_id"`
	ServiceDate  string `json:"service_date"`
	DayName      string `json:"day_name"`
	Quarter      string `json:"quarter"`
	IsSpecial    bool   `json:"is_special"`
	SpecialName  string `json:"special_name,omitempty"`
}

type ServiceSlot struct {
	SlotID          string         `json:"slot_id"`
	ServiceDayID    string         `json:"service_day_id"`
	SlotType        string         `json:"slot_type"`
	SlotName        string         `json:"slot_name"`
	AssignedGroupID sql.NullString `json:"assigned_group_id,omitempty"`
}

type MemberAvailability struct {
	AvailabilityID string `json:"availability_id"`
	MemberID       string `json:"member_id"`
	SlotID         string `json:"slot_id"`
	Status         string `json:"status"` // available, unavailable, maybe
	MarkedAt       string `json:"marked_at"`
}

// App context
type App struct {
	db       *sql.DB
	holidays map[string]string
}

// Initialize database
func (a *App) InitDB(dbPath string) error {
	var err error
	a.db, err = sql.Open("sqlite3", dbPath+"?_foreign_keys=on")
	if err != nil {
		return err
	}

	// Create tables
	schema := `
	CREATE TABLE IF NOT EXISTS groups (
		group_id TEXT PRIMARY KEY,
		group_name TEXT NOT NULL UNIQUE,
		serves_saturday BOOLEAN NOT NULL DEFAULT 1,
		serves_sunday BOOLEAN NOT NULL DEFAULT 1,
		serves_holiday BOOLEAN NOT NULL DEFAULT 0,
		leader_member_id TEXT,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS members (
		member_id TEXT PRIMARY KEY,
		member_name TEXT NOT NULL,
		group_id TEXT NOT NULL,
		nonce TEXT NOT NULL UNIQUE,
		is_leader BOOLEAN NOT NULL DEFAULT 0,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY(group_id) REFERENCES groups(group_id) ON DELETE CASCADE
	);

	CREATE TABLE IF NOT EXISTS service_days (
		service_day_id TEXT PRIMARY KEY,
		service_date DATE NOT NULL UNIQUE,
		day_name TEXT NOT NULL,
		quarter TEXT NOT NULL,
		is_special BOOLEAN DEFAULT 0,
		special_name TEXT,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS service_slots (
		slot_id TEXT PRIMARY KEY,
		service_day_id TEXT NOT NULL,
		skip_slot INTEGER DEFAULT 0,
		problems TEXT,
		slot_type TEXT NOT NULL,
		slot_name TEXT NOT NULL,
		assigned_group_id TEXT,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY(service_day_id) REFERENCES service_days(service_day_id) ON DELETE CASCADE,
		FOREIGN KEY(assigned_group_id) REFERENCES groups(group_id) ON DELETE SET NULL
	);

	CREATE TABLE IF NOT EXISTS member_availability (
		availability_id TEXT PRIMARY KEY,
		member_id TEXT NOT NULL,
		slot_id TEXT NOT NULL,
		availability_status TEXT NOT NULL,
		marked_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY(member_id) REFERENCES members(member_id) ON DELETE CASCADE,
		FOREIGN KEY(slot_id) REFERENCES service_slots(slot_id) ON DELETE CASCADE,
		UNIQUE(member_id, slot_id)
	);

	CREATE TABLE IF NOT EXISTS scheduling_deadlines (
		deadline_id TEXT PRIMARY KEY,
		quarter TEXT NOT NULL UNIQUE,
		deadline_date DATE NOT NULL,
		scheduling_year INTEGER NOT NULL,
		is_completed BOOLEAN DEFAULT 0,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS admin (
		admin_id TEXT PRIMARY KEY,
		password TEXT NOT NULL
	);

	CREATE INDEX IF NOT EXISTS idx_members_group_id ON members(group_id);
	CREATE INDEX IF NOT EXISTS idx_service_days_quarter ON service_days(quarter);
	CREATE INDEX IF NOT EXISTS idx_service_slots_day_id ON service_slots(service_day_id);
	CREATE INDEX IF NOT EXISTS idx_service_slots_assigned_group ON service_slots(assigned_group_id);
	CREATE INDEX IF NOT EXISTS idx_member_availability_member ON member_availability(member_id);
	CREATE INDEX IF NOT EXISTS idx_member_availability_slot ON member_availability(slot_id);
	`

	_, err = a.db.Exec(schema)
	if err != nil {
		return err
	}

	// Generate service days for current year and next 2 years
	currentYear := time.Now().Year()
	for year := currentYear; year <= currentYear+2; year++ {
		a.GenerateServiceDaysIfNotExist(year)
	}

	// The admin password comes from the environment so it is never stored in
	// the repo. If it is set, it is applied on every start (password rotation).
	password := os.Getenv("STAPLE_SCHEDULER_ADMIN_PASSWORD")
	if password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		_, err = a.db.Exec(`
            INSERT INTO admin (admin_id, password) VALUES ('admin', ?)
            ON CONFLICT(admin_id) DO UPDATE SET password = excluded.password
        `, string(hash))
		return err
	}

	var adminCount int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM admin`).Scan(&adminCount); err != nil {
		return err
	}
	if adminCount == 0 {
		return fmt.Errorf("no admin account: set STAPLE_SCHEDULER_ADMIN_PASSWORD on first start")
	}
	return nil
}

// Generate nonce for member access
func GenerateNonce(memberID string) string {
	hash := sha256.Sum256([]byte(memberID + time.Now().String() + uuid.New().String()))
	return hex.EncodeToString(hash[:])
}

type LoginRequest struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required"`
}

func (a *App) Login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// fetch admin row
	var storedHash string
	err := a.db.QueryRow(`SELECT password FROM admin WHERE admin_id = $1`, req.Username).
		Scan(&storedHash)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
		return
	}

	if bcrypt.CompareHashAndPassword([]byte(storedHash), []byte(req.Password)) != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
		return
	}

	token, err := auth.GenerateToken(req.Username, 15*time.Minute)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}

	// Set HTTP-only cookie (browser sends automatically with every request)
	c.SetCookie("authToken", token, 15*60, "/", "", false, true)
	// Parameters: name, value, maxAge(seconds), path, domain, secure, httpOnly

	c.JSON(http.StatusOK, gin.H{"token": token})
}

// Handler: Create Group (Admin)
func (a *App) CreateGroup(c *gin.Context) {
	var req struct {
		GroupName      string `json:"group_name" binding:"required"`
		ServesSaturday bool   `json:"serves_saturday"`
		ServesSunday   bool   `json:"serves_sunday"`
		ServesHoliday  bool   `json:"serves_holiday"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	groupID := uuid.New().String()

	_, err := a.db.Exec(
		`INSERT INTO groups (group_id, group_name, serves_saturday, serves_sunday, serves_holiday) 
		 VALUES (?, ?, ?, ?, ?)`,
		groupID, req.GroupName, req.ServesSaturday, req.ServesSunday, req.ServesHoliday,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create group"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"group_id":   groupID,
		"group_name": req.GroupName,
	})
}

// Handler: Add member to group - enforce single leader
func (a *App) AddMember(c *gin.Context) {
	var req struct {
		MemberName string `json:"member_name" binding:"required"`
		GroupID    string `json:"group_id" binding:"required"`
		IsLeader   bool   `json:"is_leader"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	// If setting as leader, check if group already has a leader
	// if req.IsLeader {
	// 	var existingLeader string
	// 	err := a.db.QueryRow(
	// 		"SELECT member_id FROM members WHERE group_id = ? AND is_leader = 1 LIMIT 1",
	// 		req.GroupID,
	// 	).Scan(&existingLeader)

	// 	if err == nil {
	// 		// Leader already exists
	// 		c.JSON(http.StatusConflict, gin.H{"error": "Group already has a leader. Remove the current leader first."})
	// 		return
	// 	} else if err != sql.ErrNoRows {
	// 		// Other database error
	// 		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
	// 		return
	// 	}
	// }

	// No leader exists, proceed
	memberID := uuid.New().String()
	nonce := GenerateNonce(memberID + req.MemberName)

	_, err := a.db.Exec(
		`INSERT INTO members (member_id, member_name, group_id, nonce, is_leader, created_at, updated_at) 
		 VALUES (?, ?, ?, ?, ?, datetime('now'), datetime('now'))`,
		memberID, req.MemberName, req.GroupID, nonce, req.IsLeader,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to add member"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"member_id": memberID,
		"nonce":     nonce,
		"message":   "Member added successfully",
	})
}

// Handler: Update member - allow changing leader status with validation
func (a *App) UpdateMember(c *gin.Context) {
	memberID := c.Param("member_id")

	var req struct {
		IsLeader *bool   `json:"is_leader,omitempty"`
		GroupID  *string `json:"group_id,omitempty"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Invalid request: %s", err)})
		return
	}

	if req.IsLeader != nil {
		// Update this members leader status
		_, err := a.db.Exec(
			"UPDATE members SET is_leader = ?, updated_at = datetime('now') WHERE member_id = ?",
			req.IsLeader, memberID,
		)

		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update member"})
			return
		}
	}

	if req.GroupID != nil && *req.GroupID != "" {
		// Update this members group
		_, err := a.db.Exec(
			"UPDATE members SET group_id = ?, updated_at = datetime('now') WHERE member_id = ?",
			*req.GroupID, memberID,
		)

		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update member"})
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{"message": "Member updated successfully"})
}

// Handler: Delete a member
func (a *App) DeleteMember(c *gin.Context) {
	memberID := c.Param("member_id")

	// Delete member
	_, err := a.db.Exec(
		"DELETE FROM members WHERE member_id = ?",
		memberID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete member"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Member deleted successfully"})
}

// Handler: Delete a group
func (a *App) DeleteGroup(c *gin.Context) {
	groupID := c.Param("group_id")

	// Delete group
	_, err := a.db.Exec(
		"DELETE FROM groups WHERE group_id = ?",
		groupID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete group"})
		return
	}

	_, err = a.db.Exec(
		"DELETE FROM members WHERE group_id = ?",
		groupID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete members"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Member deleted successfully"})
}

// Handler: Remove member leader status
func (a *App) RemoveLeader(c *gin.Context) {
	memberID := c.Param("member_id")

	_, err := a.db.Exec(
		"UPDATE members SET is_leader = 0, updated_at = datetime('now') WHERE member_id = ?",
		memberID,
	)

	if err != nil {
		fmt.Println("Failed to remove leader status:", err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Leader status removed"})
}

// Handler: Get all groups (Admin - FIXED)
func (a *App) GetGroups(c *gin.Context) {
	rows, err := a.db.Query(
		`SELECT group_id, group_name, serves_saturday, serves_sunday, serves_holiday, leader_member_id, created_at, updated_at 
		 FROM groups 
		 ORDER BY group_name`,
	)

	if err != nil {
		fmt.Printf("DEBUG: Query error %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch groups: " + err.Error()})
		return
	}
	defer rows.Close()

	groups := make([]Group, 0)

	for rows.Next() {
		var g Group
		var leaderID sql.NullString // Use pointer to handle NULL

		if err := rows.Scan(&g.GroupID, &g.GroupName, &g.ServesSaturday, &g.ServesSunday, &g.ServesHoliday, &leaderID, &g.CreatedAt, &g.UpdatedAt); err != nil {
			fmt.Printf("DEBUG: Scan error %v\n", err)
			continue
		}

		// Assign pointer value to struct
		if leaderID.Valid {
			g.LeaderID = leaderID.String
		} else {
			g.LeaderID = ""
		}

		groups = append(groups, g)
	}

	if err := rows.Err(); err != nil {
		fmt.Printf("DEBUG: rows.Err %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error iterating rows: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, groups)
}

// Handler: Get members of a group (Admin)
func (a *App) GetGroupMembers(c *gin.Context) {
	groupID := c.Param("group_id")

	rows, err := a.db.Query(
		`SELECT member_id, member_name, group_id, nonce, is_leader, created_at 
		 FROM members 
		 WHERE group_id = ? 
		 ORDER BY member_name`,
		groupID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch members"})
		return
	}
	defer rows.Close()

	var members []Member

	for rows.Next() {
		var m Member

		if err := rows.Scan(&m.MemberID, &m.MemberName, &m.GroupID, &m.Nonce, &m.IsLeader, &m.CreatedAt); err != nil {
			continue
		}

		members = append(members, m)
	}

	c.JSON(http.StatusOK, members)
}

// Handler: Mark member availability (Member Panel)
func (a *App) MarkAvailability(c *gin.Context) {
	memberID := c.Param("member_id")
	nonce := c.Param("nonce")

	var req struct {
		SlotID string `json:"slot_id" binding:"required"`
		Status string `json:"status" binding:"required,oneof=available unavailable maybe"`
	}

	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	// Verify deadline
	reqDateString := fmt.Sprintf("%.10s", req.SlotID)
	reqDate, _ := time.Parse("2006-01-02", reqDateString)
	reqYearStr := strings.Split(req.SlotID, "-")[0]
	reqYear, _ := strconv.Atoi(reqYearStr)
	currentYear := time.Now().Year()

	if reqYear < currentYear {
		c.JSON(http.StatusForbidden, gin.H{"error": "deadline passed"})
		return
	}

	reqQuarter := getQuarter(reqDate)

	var deadlineMap = map[string]int{
		"Q1": 12,
		"Q2": 3,
		"Q3": 6,
		"Q4": 9,
	}

	deadlineDay := 1
	deadlineMonth := deadlineMap[reqQuarter]
	var deadlineYear = reqYear
	if deadlineMonth == 12 {
		deadlineYear = deadlineYear - 1
	}

	deadline, _ := time.Parse("2006-01-02", fmt.Sprintf("%d-%02d-%02d", deadlineYear, deadlineMonth, deadlineDay))

	fmt.Println(deadline)

	if time.Now().After(deadline) {
		c.JSON(http.StatusForbidden, gin.H{"error": fmt.Sprintf("deadline for %s %d (%d-%02d-%02d) passed",
			reqQuarter, reqYear, deadlineYear, deadlineMonth, deadlineDay)})
		return
	}

	// Verify nonce
	var storedNonce string
	err := a.db.QueryRow(
		"SELECT nonce FROM members WHERE member_id = ?",
		memberID,
	).Scan(&storedNonce)

	if err != nil || storedNonce != nonce {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid access"})
		return
	}

	// Check if slot is in valid period
	var quarter string
	err = a.db.QueryRow(
		`SELECT sd.quarter FROM service_slots ss 
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		 WHERE ss.slot_id = ?`,
		req.SlotID,
	).Scan(&quarter)

	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid slot"})
		return
	}

	// Insert or update availability
	availID := uuid.New().String()

	_, err = a.db.Exec(
		`INSERT INTO member_availability (availability_id, member_id, slot_id, availability_status) 
		 VALUES (?, ?, ?, ?) 
		 ON CONFLICT(member_id, slot_id) DO UPDATE SET availability_status = excluded.availability_status`,
		availID, memberID, req.SlotID, req.Status,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save availability"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "saved"})
}

// Handler: Get member availability (Member Panel)
func (a *App) GetMemberAvailability(c *gin.Context) {
	memberID := c.Param("member_id")
	nonce := c.Param("nonce")

	// Verify nonce
	var storedNonce string
	err := a.db.QueryRow(
		"SELECT nonce FROM members WHERE member_id = ?",
		memberID,
	).Scan(&storedNonce)

	if err != nil || storedNonce != nonce {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid access"})
		return
	}

	// Get slots for ALL upcoming quarters (not just today onwards)
	// Return slots for current year and next year to cover all 4 quarters
	rows, err := a.db.Query(
		`SELECT ss.slot_id, ss.slot_name, sd.service_date, sd.quarter, COALESCE(ma.availability_status, 'available') as status 
		 FROM service_slots ss 
		 JOIN service_days sd ON ss.service_day_id = sd.service_day_id 
		 LEFT JOIN member_availability ma ON ss.slot_id = ma.slot_id AND ma.member_id = ? 
		 WHERE CAST(strftime('%Y', sd.service_date) AS INTEGER) >= CAST(strftime('%Y', DATE('now')) AS INTEGER) 
		 ORDER BY sd.service_date, ss.slot_type`,
		memberID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch slots"})
		return
	}
	defer rows.Close()

	var slots []map[string]interface{}

	for rows.Next() {
		var slotID, slotName, serviceDate, quarter, status string

		if err := rows.Scan(&slotID, &slotName, &serviceDate, &quarter, &status); err != nil {
			continue
		}

		slots = append(slots, map[string]interface{}{
			"slot_id":             slotID,
			"slot_name":           slotName,
			"service_date":        serviceDate,
			"quarter":             quarter,
			"availability_status": status,
		})
	}

	c.JSON(http.StatusOK, slots)
}

// Handler: Admin Dashboard
func (a *App) AdminDashboard(c *gin.Context) {
	// Get statistics
	var totalGroups, totalMembers, totalSlots int

	a.db.QueryRow("SELECT COUNT(*) FROM groups").Scan(&totalGroups)
	a.db.QueryRow("SELECT COUNT(*) FROM members").Scan(&totalMembers)
	a.db.QueryRow("SELECT COUNT(*) FROM service_slots").Scan(&totalSlots)

	c.JSON(http.StatusOK, gin.H{
		"total_groups":  totalGroups,
		"total_members": totalMembers,
		"total_slots":   totalSlots,
	})
}

// Handler: Get Holidays
func (a *App) GetHolidays(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"holidays": a.holidays,
	})
}

// Serve admin panel
func serveAdminPanel(c *gin.Context) {
	c.HTML(http.StatusOK, "admin.html", nil)
}

// Handler for the printable schedule page - just renders the HTML template
func (a *App) GetPrintableSchedule(c *gin.Context) {
	quarter := c.Param("quarter")
	year := c.Param("year")

	c.HTML(http.StatusOK, "schedule_print.html", gin.H{
		"Quarter": quarter,
		"Year":    year,
	})
}

// Serve member panel
func (a *App) serveMemberPanel(c *gin.Context) {
	memberID := c.Param("member_id")
	var member_name string
	err := a.db.QueryRow("SELECT member_name FROM members WHERE member_id = ?", memberID).Scan(&member_name)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("Failed to fetch member by ID: %s", memberID)})
		return
	}

	c.HTML(http.StatusOK, "member.html", gin.H{
		"member_name": member_name,
	})
}

func LoginPage(c *gin.Context) {
	c.HTML(http.StatusOK, "login.html", nil)
}

func ServeLinks(c *gin.Context) {
	c.HTML(http.StatusOK, "links.html", nil)
}

// Main
func main() {
	app := App{}

	// Initialize holidays from API
	if err := app.InitializeHolidays(); err != nil {
		log.Printf("Warning: Could not initialize holidays: %v", err)
	}

	// Initialize database
	if err := app.InitDB("staple-scheduler.db"); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer app.db.Close()

	// The signing key must come from the environment; it is not in the repo.
	jwtSecret := os.Getenv("STAPLE_SCHEDULER_JWT_SECRET")
	if len(jwtSecret) < 32 {
		log.Fatal("STAPLE_SCHEDULER_JWT_SECRET must be set to at least 32 characters")
	}
	auth.Init(jwtSecret)

	// Setup Gin router
	router := gin.Default()

	router.LoadHTMLGlob("./templates/*.html")

	// Serve static files
	router.GET("/login", LoginPage)
	router.POST("/auth/login", app.Login)

	// Admin routes
	admin := router.Group("/admin")
	admin.Use(auth.AdminAuth())
	{
		admin.GET("/", serveAdminPanel)
		admin.POST("/groups", app.CreateGroup)
		// admin.GET("/groups", app.GetGroups)
		admin.POST("/members", app.AddMember)
		// admin.GET("/groups/:group_id/members", app.GetGroupMembers)
		admin.DELETE("/groups/:group_id", app.DeleteGroup)
		admin.GET("/dashboard", app.AdminDashboard)
		admin.PUT("/members/:member_id", app.UpdateMember)
		admin.DELETE("/members/:member_id/leader", app.RemoveLeader)
		admin.DELETE("/members/:member_id", app.DeleteMember)
		admin.POST("/schedule/run", app.RunScheduleQuarter)                      // Trigger scheduler
		admin.GET("/schedule/:quarter/:year/details", app.GetScheduleDetails)    // View schedule
		admin.GET("/schedule/:quarter/:year/stats", app.GetScheduleStatsHandler) // Get stats
		admin.GET("/schedule/:quarter/:year/print", app.GetPrintableSchedule)    // Printable table
		admin.PUT("/schedule/assign/:slot_id", app.ManuallyAssignSlot)           // Manual reassignment
		admin.POST("/schedule/assign/skip/:slot_id", app.ManuallySkipSlot)       // Manual skip
	}

	// Member routes
	member := router.Group("/member/:member_id/:nonce")
	{
		member.GET("/availability", app.GetMemberAvailability)
		member.POST("/availability", app.MarkAvailability)
	}

	// unrestricted for links page
	router.GET("/groups", app.GetGroups)
	router.GET("/groups/:group_id/members", app.GetGroupMembers)

	// show links page
	router.GET("/links", ServeLinks)

	// Returns current holidays
	router.GET("/holidays", app.GetHolidays)

	// Member panel view
	router.GET("/member/:member_id/:nonce", app.serveMemberPanel)

	// Health check
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	router.NoRoute(LoginPage)

	port := os.Getenv("STAPLE_SCHEDULER_PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Server starting on %s", port)
	log.Printf("Admin panel: http://localhost:%s/admin", port)
	log.Printf("Member panel: http://localhost:%s/member/{memberid}/{nonce}", port)

	if err := router.Run(":" + port); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
