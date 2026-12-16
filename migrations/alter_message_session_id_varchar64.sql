USE chat_message;

ALTER TABLE message MODIFY COLUMN session_id VARCHAR(64) NOT NULL COMMENT '会话uuid';
