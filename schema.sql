-- Schema for Horse Stable Scheduling System
-- This is production-ready SQLite schema with proper constraints

-- Groups Table: Represents groups of people assigned to serve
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

-- Members Table: Individual members who belong to groups
CREATE TABLE IF NOT EXISTS members (
    member_id TEXT PRIMARY KEY,
    member_name TEXT NOT NULL,
    group_id TEXT NOT NULL,
    nonce TEXT NOT NULL UNIQUE,
    is_leader BOOLEAN NOT NULL DEFAULT 0,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY(group_id) REFERENCES groups(group_id) ON DELETE CASCADE
);

-- Service Days Table: All saturdays, sundays, and holidays for the year
CREATE TABLE IF NOT EXISTS service_days (
    service_day_id TEXT PRIMARY KEY,
    service_date DATE NOT NULL UNIQUE,
    day_name TEXT NOT NULL, -- 'Saturday', 'Sunday', 'Holiday'
    quarter TEXT NOT NULL, -- 'Q1', 'Q2', 'Q3', 'Q4'
    is_special BOOLEAN DEFAULT 0, -- Christmas, New Year, etc.
    special_name TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Service Slots Table: Morning and evening slots for each service day
CREATE TABLE IF NOT EXISTS service_slots (
    slot_id TEXT PRIMARY KEY,
    service_day_id TEXT NOT NULL,
    slot_type TEXT NOT NULL, -- 'morning' or 'evening'
    slot_name TEXT NOT NULL, -- e.g., "Saturday Evening", "Sunday Morning"
    assigned_group_id TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY(service_day_id) REFERENCES service_days(service_day_id) ON DELETE CASCADE,
    FOREIGN KEY(assigned_group_id) REFERENCES groups(group_id) ON DELETE SET NULL
);

-- Member Availability Table: Tracks member availability for each slot
CREATE TABLE IF NOT EXISTS member_availability (
    availability_id TEXT PRIMARY KEY,
    member_id TEXT NOT NULL,
    slot_id TEXT NOT NULL,
    availability_status TEXT NOT NULL, -- 'available', 'not_available', 'maybe'
    marked_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY(member_id) REFERENCES members(member_id) ON DELETE CASCADE,
    FOREIGN KEY(slot_id) REFERENCES service_slots(slot_id) ON DELETE CASCADE,
    UNIQUE(member_id, slot_id)
);

-- Scheduling Deadlines Table: Track when members must submit availability
CREATE TABLE IF NOT EXISTS scheduling_deadlines (
    deadline_id TEXT PRIMARY KEY,
    quarter TEXT NOT NULL UNIQUE, -- 'Q1', 'Q2', 'Q3', 'Q4'
    deadline_date DATE NOT NULL,
    scheduling_year INTEGER NOT NULL,
    is_completed BOOLEAN DEFAULT 0,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Admin Actions Log: Audit trail for admin changes
CREATE TABLE IF NOT EXISTS admin_actions (
    action_id TEXT PRIMARY KEY,
    admin_id TEXT,
    action_type TEXT NOT NULL, -- 'create_group', 'edit_schedule', 'generate_schedule'
    action_details TEXT,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Indices for performance
CREATE INDEX IF NOT EXISTS idx_members_group_id ON members(group_id);
CREATE INDEX IF NOT EXISTS idx_service_days_quarter ON service_days(quarter);
CREATE INDEX IF NOT EXISTS idx_service_slots_day_id ON service_slots(service_day_id);
CREATE INDEX IF NOT EXISTS idx_service_slots_assigned_group ON service_slots(assigned_group_id);
CREATE INDEX IF NOT EXISTS idx_member_availability_member ON member_availability(member_id);
CREATE INDEX IF NOT EXISTS idx_member_availability_slot ON member_availability(slot_id);

-- Enhanced Groups table with additional constraints
CREATE TABLE IF NOT EXISTS group_constraints (
    constraint_id TEXT PRIMARY KEY,
    group_id TEXT NOT NULL,
    constraint_type TEXT NOT NULL, -- 'no_consecutive_holidays', 'no_christmas_and_newyear'
    constraint_value TEXT,
    FOREIGN KEY(group_id) REFERENCES groups(group_id) ON DELETE CASCADE
);

-- Holiday Service Tracking: Special tracking for holiday patterns
CREATE TABLE IF NOT EXISTS holiday_services (
    holiday_service_id TEXT PRIMARY KEY,
    service_day_id TEXT NOT NULL,
    assigned_group_id TEXT NOT NULL,
    service_type TEXT NOT NULL, -- 'morning' or 'evening'
    special_date_info TEXT, -- e.g., 'Christmas', 'New Year Eve'
    FOREIGN KEY(service_day_id) REFERENCES service_days(service_day_id),
    FOREIGN KEY(assigned_group_id) REFERENCES groups(group_id)
);
