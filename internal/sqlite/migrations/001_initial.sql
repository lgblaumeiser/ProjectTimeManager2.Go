CREATE TABLE activities (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL CHECK (user_id <> ''),
    project_name TEXT NOT NULL,
    activity_name TEXT NOT NULL,
    project_id TEXT NOT NULL,
    activity_id TEXT NOT NULL,
    hidden INTEGER NOT NULL CHECK (hidden IN (0, 1)),
    UNIQUE (user_id, id)
);

CREATE TABLE bookings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL CHECK (user_id <> ''),
    day TEXT NOT NULL,
    start_minute INTEGER NOT NULL CHECK (start_minute BETWEEN 0 AND 1439),
    end_minute INTEGER CHECK (end_minute BETWEEN 0 AND 1440),
    activity_id INTEGER NOT NULL,
    comment TEXT NOT NULL,
    FOREIGN KEY (user_id, activity_id) REFERENCES activities (user_id, id) ON DELETE RESTRICT
);

CREATE INDEX activities_user ON activities (user_id, id);
CREATE INDEX bookings_user_day ON bookings (user_id, day, start_minute, id);
CREATE INDEX bookings_user_activity ON bookings (user_id, activity_id);