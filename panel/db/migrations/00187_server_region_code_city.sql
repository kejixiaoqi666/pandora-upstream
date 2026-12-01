-- +goose Up
-- node 模块：服务器的地区分开存国家代码与城市（显示规范「旗 + MY 马来西亚」，用户 2026-11-30 定）。
--   - region_code：ISO 3166-1 两位大写代码，认不出为空；city：城市，可空串，最长 64 字。
--   - 没有代码就没有城市（servers_region_shape）：只有城市时后台显示不出来，宁可都不存。
--   - 存量的自由文本 servers.region（后台手填或接入时按 IP 回填，有两位代码、中文名、
--     「United States California Los Angeles」这种英文全称）在这里一次回填成代码 + 城市；之后的写入
--     由 Go 的同一套口径规整（node/service/server_region.go，三张表与这里逐条一致，
--     TestServerRegionTablesMatchMigration 钉住：这里的每一条 Go 里都要有）。
--   识别口径（与 Go 的 parseServerRegion 相同）：
--     1. 空白（与 Go 的 strings.Fields 同一套 Unicode 空白，含不换行空格、全角空格）折成一个空格；
--        第一个词是两位字母且是正式代码（UK 记 GB）→ 代码，后面的是城市部分；
--     2. 否则按国家 / 地区名取最长前缀（英文不分大小写；英文名后面必须是词边界，India 不吃 Indiana）；
--     3. 城市部分去掉首尾分隔符。第一个词就是代码时后面照写的整段就是城市，不再动（「US New York City」→
--        New York City，「CN 广东省 深圳市」→ 广东省 深圳市；Down 拼回的「代码 城市」再 Up 也不丢字）；
--        国家是按名字认出来的：每段都含汉字且不止一段时只留最后一段（「中国 广东省 深圳市」→ 深圳市），
--        否则去掉打头的州 / 省英文名（后面还有词时；「California Los Angeles」→ Los Angeles）；
--     4. 城市就是国家本身（「Hong Kong」「SG Singapore」）时不存；超过 64 字截断。
--   认不出国家的行两列都留空，后台显示「—」，原文仍在 region 列里。
--
-- 原文怎么保证往返不丢：Up 不删 region 列，只是代码不再读写它（「删列分两步」：下一个版本另写迁移删掉）。
--   Down 删掉两个新列；region 原本有字的行原样就是升级前的原文；升级后才有地区的行（新建或接入时回填的，
--   region 为空）由「代码 城市」拼回，旧版本照样能显示。已知取舍：升级后在后台改过地区、而 region 原本有字的行，
--   Down 回到升级前的原文，升级后的改动不带回去（回退本来就是回到升级前）。
--
-- 锁与耗时：ALTER TABLE 拿 servers 的 ACCESS EXCLUSIVE 锁，挡住这张表的全部读写（节点心跳、后台列表、订阅拉取的
--   节点 JOIN）；加列带常量缺省不重写表，两条 CHECK 要扫一遍表；回填逐行 UPDATE。都与 servers 行数成正比，
--   服务器是几十到几百台的量级，整个迁移在毫秒到一秒内。
-- 预检：SELECT count(*), count(*) FILTER (WHERE btrim(coalesce(region, '')) <> '') FROM servers;
--   上千台时先在库副本上量一次。想先看回填结果，可在副本上跑完 Up 后：
--   SELECT region, region_code, city FROM servers ORDER BY region_code NULLS FIRST;
-- 失败回滚：整个迁移一个事务，任一步失败（含 lock_timeout 超时）全部回滚，库保持原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE servers
  ADD COLUMN region_code text CHECK (region_code ~ '^[A-Z]{2}$'),
  ADD COLUMN city text NOT NULL DEFAULT '' CHECK (char_length(city) <= 64),
  ADD CONSTRAINT servers_region_shape CHECK (region_code IS NOT NULL OR city = '');

-- +goose StatementBegin
DO $$
DECLARE
  -- ISO 3166-1 正式分配的代码（Go 的 serverISOCodes）
  iso CONSTANT text[] := string_to_array(
    'AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ '
    'CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR '
    'GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP '
    'KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT '
    'MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW '
    'SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG '
    'UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW', ' ');
  -- 国家 / 地区名（小写）→ 代码（Go 的 serverRegionNames）
  names CONSTANT text[] := ARRAY[
    'HK=香港', 'HK=中国香港', 'HK=中国 香港', 'HK=香港特别行政区', 'HK=中国香港特别行政区', 'HK=中国 香港特别行政区',
    'HK=hong kong', 'HK=hongkong', 'HK=hong kong sar', 'HK=china hong kong',
    'MO=澳门', 'MO=澳門', 'MO=中国澳门', 'MO=中国 澳门', 'MO=澳门特别行政区', 'MO=中国 澳门特别行政区',
    'MO=macau', 'MO=macao', 'MO=china macau', 'MO=china macao',
    'TW=台湾', 'TW=臺灣', 'TW=中国台湾', 'TW=中国 台湾', 'TW=台湾省', 'TW=中国 台湾省', 'TW=taiwan', 'TW=china taiwan',
    'CN=中国', 'CN=中国大陆', 'CN=中华人民共和国', 'CN=china', 'CN=mainland china',
    'JP=日本', 'JP=japan',
    'SG=新加坡', 'SG=singapore',
    'KR=韩国', 'KR=南韩', 'KR=大韩民国', 'KR=korea', 'KR=south korea', 'KR=republic of korea',
    'US=美国', 'US=美利坚合众国', 'US=united states', 'US=united states of america', 'US=usa', 'US=us',
    'GB=英国', 'GB=united kingdom', 'GB=great britain', 'GB=britain', 'GB=uk',
    'DE=德国', 'DE=germany',
    'FR=法国', 'FR=france',
    'NL=荷兰', 'NL=netherlands', 'NL=the netherlands', 'NL=holland',
    'CA=加拿大', 'CA=canada',
    'AU=澳大利亚', 'AU=澳洲', 'AU=australia',
    'MY=马来西亚', 'MY=malaysia',
    'TH=泰国', 'TH=thailand',
    'VN=越南', 'VN=vietnam', 'VN=viet nam',
    'PH=菲律宾', 'PH=philippines',
    'ID=印度尼西亚', 'ID=印尼', 'ID=indonesia',
    'IN=印度', 'IN=india',
    'RU=俄罗斯', 'RU=russia', 'RU=russian federation',
    'TR=土耳其', 'TR=turkey', 'TR=turkiye',
    'AE=阿联酋', 'AE=阿拉伯联合酋长国', 'AE=united arab emirates', 'AE=uae',
    'BR=巴西', 'BR=brazil',
    'IT=意大利', 'IT=italy',
    'ES=西班牙', 'ES=spain',
    'CH=瑞士', 'CH=switzerland',
    'SE=瑞典', 'SE=sweden',
    'PL=波兰', 'PL=poland',
    'FI=芬兰', 'FI=finland',
    'IE=爱尔兰', 'IE=ireland',
    'AT=奥地利', 'AT=austria',
    'BE=比利时', 'BE=belgium',
    'NO=挪威', 'NO=norway',
    'DK=丹麦', 'DK=denmark',
    'CZ=捷克', 'CZ=czechia', 'CZ=czech republic',
    'RO=罗马尼亚', 'RO=romania',
    'BG=保加利亚', 'BG=bulgaria',
    'LU=卢森堡', 'LU=luxembourg',
    'PT=葡萄牙', 'PT=portugal',
    'UA=乌克兰', 'UA=ukraine',
    'KZ=哈萨克斯坦', 'KZ=kazakhstan',
    'IL=以色列', 'IL=israel',
    'SA=沙特阿拉伯', 'SA=沙特', 'SA=saudi arabia',
    'ZA=南非', 'ZA=south africa',
    'NZ=新西兰', 'NZ=new zealand',
    'MX=墨西哥', 'MX=mexico',
    'AR=阿根廷', 'AR=argentina',
    'CL=智利', 'CL=chile',
    'KH=柬埔寨', 'KH=cambodia',
    'MN=蒙古', 'MN=mongolia',
    'PK=巴基斯坦', 'PK=pakistan',
    'BD=孟加拉国', 'BD=孟加拉', 'BD=bangladesh',
    'EG=埃及', 'EG=egypt',
    'NG=尼日利亚', 'NG=nigeria'
  ];
  -- 各国常见的一级行政区英文名（小写；Go 的 serverSubdivisions）：「国家 州 城市」里去掉州
  subdivisions CONSTANT text[] := ARRAY[
    'US=alabama', 'US=alaska', 'US=arizona', 'US=arkansas', 'US=california', 'US=colorado', 'US=connecticut',
    'US=delaware', 'US=florida', 'US=georgia', 'US=hawaii', 'US=idaho', 'US=illinois', 'US=indiana', 'US=iowa',
    'US=kansas', 'US=kentucky', 'US=louisiana', 'US=maine', 'US=maryland', 'US=massachusetts', 'US=michigan',
    'US=minnesota', 'US=mississippi', 'US=missouri', 'US=montana', 'US=nebraska', 'US=nevada', 'US=new hampshire',
    'US=new jersey', 'US=new mexico', 'US=new york', 'US=north carolina', 'US=north dakota', 'US=ohio', 'US=oklahoma',
    'US=oregon', 'US=pennsylvania', 'US=rhode island', 'US=south carolina', 'US=south dakota', 'US=tennessee',
    'US=texas', 'US=utah', 'US=vermont', 'US=virginia', 'US=washington', 'US=west virginia', 'US=wisconsin',
    'US=wyoming', 'US=district of columbia',
    'CA=ontario', 'CA=quebec', 'CA=british columbia', 'CA=alberta', 'CA=manitoba', 'CA=saskatchewan',
    'CA=nova scotia', 'CA=new brunswick', 'CA=newfoundland and labrador', 'CA=prince edward island',
    'CA=northwest territories', 'CA=yukon', 'CA=nunavut',
    'AU=new south wales', 'AU=victoria', 'AU=queensland', 'AU=western australia', 'AU=south australia',
    'AU=tasmania', 'AU=australian capital territory', 'AU=northern territory',
    'GB=england', 'GB=scotland', 'GB=wales', 'GB=northern ireland',
    'DE=baden-wurttemberg', 'DE=bavaria', 'DE=berlin', 'DE=brandenburg', 'DE=bremen',
    'DE=hamburg', 'DE=hesse', 'DE=lower saxony', 'DE=mecklenburg-vorpommern', 'DE=north rhine-westphalia',
    'DE=rhineland-palatinate', 'DE=saarland', 'DE=saxony', 'DE=saxony-anhalt', 'DE=schleswig-holstein',
    'DE=thuringia',
    'NL=north holland', 'NL=south holland', 'NL=utrecht', 'NL=flevoland', 'NL=gelderland', 'NL=groningen',
    'NL=friesland', 'NL=drenthe', 'NL=overijssel', 'NL=limburg', 'NL=north brabant', 'NL=zeeland',
    'FR=ile-de-france', 'FR=auvergne-rhone-alpes',
    'FR=hauts-de-france', 'FR=grand est', 'FR=occitanie', 'FR=occitania', 'FR=nouvelle-aquitaine', 'FR=normandy',
    'FR=normandie', 'FR=brittany', 'FR=bretagne', 'FR=pays de la loire', 'FR=centre-val de loire', 'FR=corsica',
    'JP=tokyo', 'JP=osaka', 'JP=kanagawa', 'JP=saitama', 'JP=chiba', 'JP=aichi', 'JP=fukuoka', 'JP=hokkaido',
    'JP=hyogo', 'JP=kyoto',
    'KR=seoul', 'KR=gyeonggi-do', 'KR=gyeonggi', 'KR=incheon', 'KR=busan',
    'MY=selangor', 'MY=johor', 'MY=penang', 'MY=kuala lumpur',
    'IN=maharashtra', 'IN=karnataka', 'IN=tamil nadu', 'IN=telangana', 'IN=haryana', 'IN=delhi',
    'IN=national capital territory of delhi'
  ];
  -- 城市部分首尾要去掉的分隔符（Go 的 serverRegionSeps）
  seps CONSTANT text := ' ,，、·・-/|:：';
  r record;
  s text;
  code text;
  rest text;
  best text;
  entry text;
  nm text;
  tokens text[];
  code_given boolean;
BEGIN
  FOR r IN SELECT id, region FROM servers WHERE btrim(coalesce(region, '')) <> '' LOOP
    -- Go 的 unicode.IsSpace 全集：ASCII 空白、U+0085、U+00A0、U+1680、U+2000–U+200A、U+2028、U+2029、U+202F、U+205F、U+3000
    s := btrim(regexp_replace(r.region, '[\s\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+', ' ', 'g'));
    code := NULL;
    code_given := false;
    rest := '';
    -- 1. 第一个词是两位代码
    tokens := string_to_array(s, ' ');
    IF tokens[1] ~ '^[A-Za-z]{2}$' THEN
      code := upper(tokens[1]);
      IF code = 'UK' THEN
        code := 'GB';
      END IF;
      IF code = ANY (iso) THEN
        rest := substr(s, 4);
        code_given := true;
      ELSE
        code := NULL;
      END IF;
    END IF;
    -- 2. 国家 / 地区名取最长前缀
    IF code IS NULL THEN
      best := NULL;
      FOREACH entry IN ARRAY names LOOP
        nm := split_part(entry, '=', 2);
        IF lower(left(s, length(nm))) = nm
           AND (nm !~ '[a-z0-9]$' OR substr(s, length(nm) + 1, 1) !~ '^[A-Za-z0-9]$')
           AND (best IS NULL OR length(nm) > length(best)) THEN
          best := nm;
          code := split_part(entry, '=', 1);
        END IF;
      END LOOP;
      IF best IS NOT NULL THEN
        rest := substr(s, length(best) + 1);
      END IF;
    END IF;
    CONTINUE WHEN code IS NULL;
    -- 3. 城市部分
    rest := btrim(rest, seps);
    tokens := string_to_array(rest, ' ');
    IF code_given THEN
      NULL; -- 首词是代码：后面照写的整段就是城市
    ELSIF array_length(tokens, 1) > 1
       AND NOT EXISTS (SELECT 1 FROM unnest(tokens) t WHERE t !~ '[\u4e00-\u9fff]') THEN
      rest := tokens[array_length(tokens, 1)];
    ELSE
      best := NULL;
      FOREACH entry IN ARRAY subdivisions LOOP
        CONTINUE WHEN split_part(entry, '=', 1) <> code;
        nm := split_part(entry, '=', 2);
        IF length(rest) > length(nm)
           AND lower(left(rest, length(nm))) = nm
           AND substr(rest, length(nm) + 1, 1) !~ '^[A-Za-z0-9]$'
           AND (best IS NULL OR length(nm) > length(best)) THEN
          best := nm;
        END IF;
      END LOOP;
      IF best IS NOT NULL THEN
        rest := btrim(substr(rest, length(best) + 1), seps);
      END IF;
    END IF;
    -- 4. 城市就是国家本身不存；超长截断
    IF upper(rest) = code OR (code || '=' || lower(rest)) = ANY (names) THEN
      rest := '';
    END IF;
    rest := btrim(left(rest, 64));
    UPDATE servers SET region_code = code, city = rest WHERE id = r.id;
  END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 升级后才有地区的行（region 为空）由「代码 城市」拼回；原本有字的行就是升级前的原文，不动
UPDATE servers SET region = left(concat_ws(' ', region_code, nullif(city, '')), 64)
 WHERE btrim(coalesce(region, '')) = '' AND region_code IS NOT NULL;

ALTER TABLE servers
  DROP CONSTRAINT servers_region_shape,
  DROP COLUMN city,
  DROP COLUMN region_code;
