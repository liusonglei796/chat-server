ALTER TABLE group_info
ADD UNIQUE INDEX idx_owner_name (owner_id, name);
