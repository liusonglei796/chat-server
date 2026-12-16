USE chat_friendship;

ALTER TABLE user_friendship
ADD COLUMN version BIGINT NOT NULL DEFAULT 1 COMMENT '乐观锁版本号';
