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
	"sync"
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

// App context
type App struct {
	db          *sql.DB
	holidays    map[string]string
	loginMu     sync.Mutex
	loginLimits map[string]*loginLimit
}

// shortcut: in-memory login limit, resets on restart; enough for one admin.
type loginLimit struct {
	count int
	reset time.Time
}

// Initialize database
func (a *App) InitDB(dbPath string) error {
	var err error
	a.db, err = sql.Open("sqlite3", dbPath+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000")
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

// clientIP uses the last X-Forwarded-For entry, which is the address Caddy
// appended. Earlier entries can be supplied by the client.
func clientIP(c *gin.Context) string {
	if xff := c.GetHeader("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	return c.ClientIP()
}

const (
	maxLoginAttempts = 10
	loginWindow      = 5 * time.Minute
)

func (a *App) allowLogin(ip string) bool {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.loginLimits == nil {
		a.loginLimits = make(map[string]*loginLimit)
	}
	now := time.Now()
	l := a.loginLimits[ip]
	if l == nil || now.After(l.reset) {
		l = &loginLimit{reset: now.Add(loginWindow)}
		a.loginLimits[ip] = l
	}
	if l.count >= maxLoginAttempts {
		return false
	}
	l.count++
	return true
}

func (a *App) loginOK(ip string) {
	a.loginMu.Lock()
	delete(a.loginLimits, ip)
	a.loginMu.Unlock()
}

func (a *App) Login(c *gin.Context) {
	ip := clientIP(c)
	if !a.allowLogin(ip) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many attempts, try again later"})
		return
	}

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
	a.loginOK(ip)

	token, err := auth.GenerateToken(req.Username, 15*time.Minute)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}

	// Set HTTP-only cookie (browser sends automatically with every request).
	// Caddy terminates TLS, so also trust its X-Forwarded-Proto header.
	secure := c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https"
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie("authToken", token, 15*60, "/", "", secure, true)

	c.JSON(http.StatusOK, gin.H{"message": "logged in"})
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

	c.JSON(http.StatusOK, gin.H{"message": "Group deleted successfully"})
}

// Handler: Remove member leader status
func (a *App) RemoveLeader(c *gin.Context) {
	memberID := c.Param("member_id")

	_, err := a.db.Exec(
		"UPDATE members SET is_leader = 0, updated_at = datetime('now') WHERE member_id = ?",
		memberID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to remove leader status"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Leader status removed"})
}

// Handler: Get all groups (Admin - FIXED)
func (a *App) GetGroups(c *gin.Context) {
	rows, err := a.db.Query(
		`SELECT group_id, group_name, serves_saturday, serves_sunday, serves_holiday, created_at, updated_at 
		 FROM groups 
		 ORDER BY group_name`,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch groups"})
		return
	}
	defer rows.Close()

	groups := make([]Group, 0)

	for rows.Next() {
		var g Group

		if err := rows.Scan(&g.GroupID, &g.GroupName, &g.ServesSaturday, &g.ServesSunday, &g.ServesHoliday, &g.CreatedAt, &g.UpdatedAt); err != nil {
			continue
		}

		groups = append(groups, g)
	}

	if err := rows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error iterating rows"})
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
	var expires int64
	if v, ok := c.Get("tokenExpiresAt"); ok {
		expires, _ = v.(int64)
	}
	c.HTML(http.StatusOK, "admin.html", gin.H{"token_expires_at": expires})
}

func rootRedirect(c *gin.Context) {
	c.Redirect(http.StatusFound, "/admin")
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
	router.Static("/static", "./static")

	// Serve static files
	router.GET("/", rootRedirect)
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
		admin.GET("/schedule/:quarter/:year/gaps", app.GetScheduleGaps)          // Service gaps per group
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

	router.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	})

	port := os.Getenv("STAPLE_SCHEDULER_PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Server starting on %s", port)
	log.Printf("Admin panel: http://localhost:%s/admin", port)
	log.Printf("Member panel: http://localhost:%s/member/{memberid}/{nonce}", port)

	if err := router.Run("127.0.0.1:" + port); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
