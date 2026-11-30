-- +goose Up
-- identity：迁入账号的旧口令哈希（迁移专用，限期）。从 Xboard 迁来的用户口令是 bcrypt，我们的 user_passwords 只收 Argon2id
-- （CHECK 不放宽）。迁入时把 bcrypt 哈希放进这张表；用户第一次登录，面板用 bcrypt 验口令，验过立刻写成 Argon2id
-- 并删掉这一行。口令被重置、修改、清除（任何写 user_passwords 的动作）时由触发器同步删掉旧哈希，旧口令不会在改密后继续可用。
-- 超过保留期（identity 的每日保留期任务，730 天）还没登录过的账号，旧哈希被清掉，走「找回密码」。
--
-- 锁与耗时：建新表；在 user_passwords 上加触发器要短暂拿 SHARE ROW EXCLUSIVE 锁（与表行数无关）。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE user_legacy_passwords (
  user_id     uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  algo        text NOT NULL CHECK (algo = 'bcrypt'),
  hash        text NOT NULL CHECK (hash ~ '^\$2[abxy]\$[0-9]{2}\$[./A-Za-z0-9]{53}$'),
  imported_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX user_legacy_passwords_imported_idx ON user_legacy_passwords (imported_at);

-- +goose StatementBegin
CREATE FUNCTION clear_legacy_password() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    DELETE FROM user_legacy_passwords WHERE user_id = OLD.user_id;
    RETURN OLD;
  END IF;
  DELETE FROM user_legacy_passwords WHERE user_id = NEW.user_id;
  RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER user_passwords_clear_legacy
  AFTER INSERT OR UPDATE OR DELETE ON user_passwords
  FOR EACH ROW EXECUTE FUNCTION clear_legacy_password();

-- +goose Down
-- 不可逆的部分（P3.4 补注释）：还没登录过、口令仍是迁入时旧系统哈希的账号，旧哈希随表一起删掉，
-- 退回后这些账号只能走找回密码；要回退先确认表里没有行（SELECT count(*) FROM user_legacy_passwords）。
DROP TRIGGER user_passwords_clear_legacy ON user_passwords;
DROP FUNCTION clear_legacy_password();
DROP TABLE user_legacy_passwords;
