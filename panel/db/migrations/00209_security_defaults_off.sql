-- +goose Up
-- 朋友版合并 P3.6（用户 2026-11-30 定）：会留下用户行踪或主动拦人的功能，新装以后缺省都不工作，管理员在后台打开才算数；
-- 但已经在用这些功能的部署，升级不能把它们关掉。所以这里按库里的实际数据判定「在用」：在用的种成开，新装和没用过的种成关。
-- 属 settings（feature_switches 的三行）与 security（node_defense_settings 的缺省值）；判定只读 access、identity、node、security 的表，
-- 是迁移这一刻的一次性判断，之后开关就是普通开关。编号是临时的，与别的 P3 步骤撞号时后合的一方改号。
-- 原号 00180，12-01 让给朋友生产库已应用的 00180_chain_group_route.sql，顺延到 00207（M4）；12-02 又让出 00182、00183，
-- 再顺延到 00209（Y1）。内容只改了这几行。
--   00180–00208 没有改动本迁移判定所读的行与列，也不读它种下的开关与缺省值（逐个核过，见 panel-migrations.md），挪后判定结果不变。
--
-- 一、三个降级开关（开关缺行按开启，所以必须种行；先例 00167）。种成开还是关，各看一件事：
--   security.access_evidence  访问留证：面板收不收、存不存节点上报的「哪个账号从哪个来源连了哪个目标」。
--       在用 = 近 35 天内有节点上报过：access_windows 有近 35 天收到的窗口登记，或 access_status 有近 35 天的健康上报。
--       35 天是窗口登记的保留期，也是面板还肯收的最老窗口；更早的数据说明留证曾经开过、现在节点已经不报了。
--       关着时面板不向节点声明 access_v1（节点不上传），已经连着的节点发来的也丢弃。
--   security.device_probe     设备特征上报：用户端登录后上报的浏览器与设备特征收不收。
--       在用 = user_device_probes 有行（保留 90 天，有行就是 90 天内有用户上报过）。关着时接口回 503，不落库。
--   security.ip_intel_fetch   外部 IP 情报：面板去不去公网下载 ASN 表、Tor 出口名单、云厂商地址段。
--       在用 = ip_intel_datasets 有行（下载成功过才会有）。关着时定时任务直接返回，已经下载过的数据继续用，不删。
--
-- 二、节点防御缺省关：node_defense_settings.mode 的列缺省值 enforce → off；全局那一行只在「没人用过」时改成 off。
--   「用过」是下面任何一条，满足就保持原值不动：
--     · 后台保存过全局开关（revision > 1；节点池覆盖动的是 group_revision 与 push_revision，不动 revision）；
--     · 后台保存过任何一条策略（node_defense_policies.revision > 1：封国内机房 cn_datacenter、灰名单 greylist。
--       策略单独存，改它不动全局开关的 revision，但它要全局开关开着才生效）；
--     · 有按节点池的覆盖（node_defense_group_settings 有行），或者改过节点池覆盖（group_revision > 0：覆盖后来删光了也算用过）；
--     · 出过规则（node_defense_rules 有行，手工的、自动的都算）；
--     · 近 30 天有节点回报过防御状态（node_defense_status）：防御层正在节点上跑。
--   改成 off 的同时取一个新的 push_revision：节点只接受更大的下发修订号。
--   节点池覆盖本身不动：全局与覆盖逐级取最保守的一档，全局 off 时覆盖写什么都是 off。
--
-- 不在这里处理的两样：
--   · 内鬼组假订阅的发布开关 release.security.insider_group 由 00167 种成关闭；已经跑过 00167 的库里那一行是管理员自己开或关的结果，
--     这里不碰（开着的保持开，暂停着的保持暂停）。
--   · 站点风控（guard_settings）的模式与各项拦截是已有的行，升级不改。
--
-- 锁与耗时：feature_switches 只有个位数行；node_defense_settings 是单行表，改列缺省值只动系统表，不重写。
--   判定都是 EXISTS：access_windows 走 received_at 索引，其余是「表里有没有行」，瞬间完成。
-- 预检：想知道这次升级后各项会是什么，先查
--   SELECT mode, revision FROM node_defense_settings;
--   SELECT count(*) FROM access_windows WHERE received_at > now() - interval '35 days';
--   SELECT count(*) FROM user_device_probes;  SELECT count(*) FROM ip_intel_datasets;
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

INSERT INTO feature_switches (code, enabled, reason)
SELECT s.code, s.in_use, CASE WHEN s.in_use THEN NULL ELSE s.off_reason END
  FROM (VALUES
    ('security.access_evidence',
     EXISTS (SELECT 1 FROM access_windows WHERE received_at > now() - interval '35 days')
       OR EXISTS (SELECT 1 FROM access_status WHERE reported_at > now() - interval '35 days'),
     '缺省关闭：要留证时在后台打开'),
    ('security.device_probe',
     EXISTS (SELECT 1 FROM user_device_probes),
     '缺省关闭：要收设备特征时在后台打开'),
    ('security.ip_intel_fetch',
     EXISTS (SELECT 1 FROM ip_intel_datasets),
     '缺省关闭：要下载外部 IP 情报时在后台打开')
  ) AS s(code, in_use, off_reason);

ALTER TABLE node_defense_settings ALTER COLUMN mode SET DEFAULT 'off';

UPDATE node_defense_settings
   SET mode = 'off',
       push_revision = nextval('node_defense_settings_push_seq')
 WHERE id AND revision = 1 AND group_revision = 0 AND mode <> 'off'
   AND NOT EXISTS (SELECT 1 FROM node_defense_policies WHERE revision > 1)
   AND NOT EXISTS (SELECT 1 FROM node_defense_group_settings)
   AND NOT EXISTS (SELECT 1 FROM node_defense_rules)
   AND NOT EXISTS (SELECT 1 FROM node_defense_status WHERE reported_at > now() - interval '30 days');

-- +goose Down
-- 退回上一版的缺省：列缺省值回 enforce；没被人改过（revision = 1）又是 off 的那一行，只可能是本迁移改的或新装时按新缺省写的，
-- 退回 enforce 就是上一版在同一个部署上的样子。管理员自己保存过的值不动。三个开关删行（上一版没有它们，缺行按开启）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

UPDATE node_defense_settings
   SET mode = 'enforce',
       push_revision = nextval('node_defense_settings_push_seq')
 WHERE id AND revision = 1 AND mode = 'off';

ALTER TABLE node_defense_settings ALTER COLUMN mode SET DEFAULT 'enforce';

DELETE FROM feature_switches
 WHERE code IN ('security.access_evidence', 'security.device_probe', 'security.ip_intel_fetch');
