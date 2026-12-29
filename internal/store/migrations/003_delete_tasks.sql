-- The highest IDs that deleted rows had. An ID is never used again, because
-- branches, worktrees and the memory of the user refer to it.
CREATE TABLE last_ids (
  tasks      INTEGER NOT NULL,
  work_items INTEGER NOT NULL
);
INSERT INTO last_ids VALUES (0, 0);
