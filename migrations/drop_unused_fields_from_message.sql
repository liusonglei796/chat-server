USE chat_message;

ALTER TABLE message
  DROP COLUMN status,
  DROP COLUMN send_at;
