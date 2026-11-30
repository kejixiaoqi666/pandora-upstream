-- +goose Up
-- 客服消息编辑 / 撤回：消息原文仍只追加，当前展示状态单独存储。
-- 迁移只新增一张按消息唯一的当前状态表；正文不保留历史版本，避免复制工单隐私。
SET LOCAL lock_timeout = '5s';
CREATE TABLE ticket_message_revisions (
  message_id uuid PRIMARY KEY REFERENCES ticket_messages (id) ON DELETE CASCADE,
  body text NOT NULL,
  withdrawn boolean NOT NULL DEFAULT false,
  version integer NOT NULL CHECK (version >= 2),
  updated_by uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE ticket_message_revisions;
