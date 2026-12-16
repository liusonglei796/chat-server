ALTER TABLE message
ADD COLUMN client_msg_id VARCHAR(64) DEFAULT NULL COMMENT '客户端消息唯一标识（幂等去重）';

ALTER TABLE message
ADD UNIQUE INDEX uk_client_msg_id (client_msg_id);
