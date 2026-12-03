package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 删服务器在写完全部数据、只差最后一条审计时才遇到可重试错误（C2f 第四轮审查建议）：触发器让 server.delete 的审计第一次插入回
// 40001。单独调用时整笔回滚重来，第二次成功，只留一条审计、推送只发一遍；在外层事务里调用时不重试（外层事务已经中止，重试只会拿到
// 25P02），把原始错误交给外层。
func TestServerDeleteRetryAfterWritesPG(t *testing.T) {
	for _, outer := range []bool{false, true} {
		t.Run(fmt.Sprintf("外层事务=%v", outer), func(t *testing.T) {
			e, ctx := newInvEnvCommitted(t)
			srv := e.server(t, ctx, "retry-after-writes")
			n := e.ssNode(t, ctx, srv.ID, "retry-after-writes-n", 28102)
			pub, spy := newRTSpy(t, realtime.ChannelAdmin())
			e.svc.UseRealtime(pub)
			setup := fmt.Sprintf(`CREATE SEQUENCE c2f_retry_calls;
				CREATE FUNCTION c2f_retry_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
					IF NEW.action = 'server.delete' AND NEW.resource_id = '%s'::uuid AND nextval('c2f_retry_calls') <= 1 THEN
						RAISE EXCEPTION 'c2f injected serialization failure' USING ERRCODE = '40001';
					END IF;
					RETURN NEW;
				END $$;
				CREATE TRIGGER c2f_retry_fail BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION c2f_retry_fail();`, srv.ID)
			if err := e.exec(ctx, setup); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := e.exec(context.Background(), `DROP TRIGGER c2f_retry_fail ON audit_events; DROP FUNCTION c2f_retry_fail(); DROP SEQUENCE c2f_retry_calls;`); err != nil {
					t.Error(err)
				}
			})
			var err error
			if outer {
				err = e.svc.tx.Do(ctx, func(c context.Context) error { return e.svc.DeleteServer(c, srv.ID, srv.RowVersion) })
			} else {
				err = e.svc.DeleteServer(ctx, srv.ID, srv.RowVersion)
			}
			var calls, audits int
			var deleted bool
			if x := e.row(ctx, `SELECT last_value FROM c2f_retry_calls`).Scan(&calls); x != nil {
				t.Fatal(x)
			}
			if x := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'server.delete' AND resource_id = ?`, srv.ID).Scan(&audits); x != nil {
				t.Fatal(x)
			}
			if x := e.row(ctx, `SELECT deleted_at IS NOT NULL FROM servers WHERE id = ?`, srv.ID).Scan(&deleted); x != nil {
				t.Fatal(x)
			}
			if outer {
				if err == nil || !strings.Contains(err.Error(), "40001") || calls != 1 || audits != 0 || deleted {
					t.Fatalf("外层事务里应只试一次、交出原始的 40001，什么都不改：err=%v calls=%d audits=%d deleted=%v", err, calls, audits, deleted)
				}
			} else {
				if err != nil || calls != 2 || audits != 1 || !deleted {
					t.Fatalf("第二次应整笔成功、只留一条审计：err=%v calls=%d audits=%d deleted=%v", err, calls, audits, deleted)
				}
				spy.expect(t, realtime.ChannelAdmin(), realtime.TopicNodes, map[string]any{"table": "servers", "op": "DELETE", "id": srv.ID.String()})
				spy.expect(t, realtime.ChannelAdmin(), realtime.TopicNodes, map[string]any{"table": "nodes", "op": "UPDATE", "id": n.ID.String()})
			}
			spy.expectNoneOn(t, realtime.ChannelAdmin(), 200*time.Millisecond)
		})
	}
}
