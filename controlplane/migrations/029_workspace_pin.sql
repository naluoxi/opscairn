-- Durable confirmation guard. Set before dispatch, clear after acknowledged unpin.
ALTER TABLE ai_workspace_volumes ADD COLUMN pin_guard text NOT NULL DEFAULT '';
