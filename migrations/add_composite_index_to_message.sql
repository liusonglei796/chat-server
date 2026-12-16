USE chat_message;

ALTER TABLE message ADD INDEX idx_session_uuid (session_id, uuid DESC);

ALTER TABLE message ADD INDEX idx_receive_uuid (receive_id, uuid DESC);
