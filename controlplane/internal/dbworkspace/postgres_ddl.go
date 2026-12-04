package dbworkspace

// PostgreSQL has no SHOW CREATE. Use its catalog deparsers for object
// definitions and reject table shapes whose definition we cannot reproduce.
// Roles, grants and separately managed dependencies are outside this export.
// The server-maintained pg_attver option is independent of the column DDL.
const postgresObjectDDL = `
WITH target AS (
  SELECT c.*, format('%I.%I', n.nspname, c.relname) AS qualified
  FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('r','v')
    AND c.relpersistence<>'t'
    AND n.nspname NOT IN ('pg_catalog','information_schema')
    AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%'
    AND has_schema_privilege(n.oid,'USAGE')
    AND has_table_privilege(c.oid,'SELECT')
    AND (c.relkind<>'v' OR pg_has_role(c.relowner,'USAGE'))
    AND NOT c.relispartition AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity
    AND NOT EXISTS (SELECT 1 FROM pg_inherits WHERE inhrelid=c.oid OR inhparent=c.oid)
    AND NOT EXISTS (SELECT 1 FROM pg_policy WHERE polrelid=c.oid)
    AND NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid=c.oid AND NOT tgisinternal
      AND (c.relkind<>'r' OR tgenabled NOT IN ('O','D','R','A')))
    AND NOT EXISTS (SELECT 1 FROM pg_rewrite WHERE ev_class=c.oid AND rulename<>'_RETURN')
    AND NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=c.oid AND contype NOT IN ('p','u','f','c','x'))
    AND NOT EXISTS (
      SELECT 1 FROM pg_constraint k JOIN pg_class referenced ON referenced.oid=k.confrelid
      WHERE k.conrelid=c.oid AND k.contype='f'
        AND (NOT has_schema_privilege(referenced.relnamespace,'USAGE') OR NOT has_table_privilege(referenced.oid,'SELECT')))
    AND NOT EXISTS (
      SELECT 1 FROM pg_attribute a JOIN pg_type typ ON typ.oid=a.atttypid
      WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
        AND (EXISTS (SELECT 1 FROM pg_options_to_table(a.attoptions) WHERE option_name<>'pg_attver')
          OR a.attstorage<>typ.typstorage
          OR coalesce(to_jsonb(a)->>'attcompression','')<>'' OR a.attstattarget>=0))
    AND NOT EXISTS (
      SELECT 1 FROM pg_index i JOIN pg_class ix ON ix.oid=i.indexrelid
      WHERE i.indrelid=c.oid AND (NOT i.indisvalid OR i.indisclustered OR i.indisreplident
        OR (EXISTS (SELECT 1 FROM pg_constraint k
          WHERE k.conindid=i.indexrelid AND k.conrelid=c.oid AND k.contype IN ('p','u','x'))
          AND (ix.reloptions IS NOT NULL OR ix.reltablespace<>0))))
    AND NOT EXISTS (SELECT 1 FROM pg_class toast WHERE toast.oid=c.reltoastrelid AND toast.reloptions IS NOT NULL)
    AND (c.relkind='v' OR (c.relreplident='d' AND c.reloptions IS NULL AND c.reltablespace=0
      AND c.relam=(SELECT oid FROM pg_am WHERE amname='heap')))
), attributes AS (
  SELECT t.oid, a.attnum, a.attname,
      format('%I %s',a.attname,format_type(a.atttypid,a.atttypmod))
      || CASE WHEN a.attcollation<>typ.typcollation THEN format(' COLLATE %I.%I',nc.nspname,co.collname) ELSE '' END
      || CASE WHEN a.attidentity<>'' THEN format(
          ' GENERATED %s AS IDENTITY (SEQUENCE NAME %s INCREMENT BY %s MINVALUE %s MAXVALUE %s START WITH %s CACHE %s %s)',
          CASE a.attidentity WHEN 'a' THEN 'ALWAYS' ELSE 'BY DEFAULT' END,
          seq.seqrelid::regclass,seq.seqincrement,seq.seqmin,seq.seqmax,seq.seqstart,seq.seqcache,
          CASE seq.seqcycle WHEN true THEN 'CYCLE' ELSE 'NO CYCLE' END)
        WHEN a.attgenerated<>'' THEN format(' GENERATED ALWAYS AS (%s) %s',pg_get_expr(ad.adbin,ad.adrelid),
          CASE a.attgenerated WHEN 'v' THEN 'VIRTUAL' ELSE 'STORED' END)
        WHEN ad.oid IS NOT NULL THEN ' DEFAULT ' || pg_get_expr(ad.adbin,ad.adrelid)
        ELSE '' END
      || CASE WHEN a.attnotnull THEN ' NOT NULL' ELSE '' END AS definition
  FROM target t JOIN pg_attribute a ON a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped
    JOIN pg_type typ ON typ.oid=a.atttypid
    LEFT JOIN pg_attrdef ad ON ad.adrelid=t.oid AND ad.adnum=a.attnum
    LEFT JOIN pg_collation co ON co.oid=a.attcollation
    LEFT JOIN pg_namespace nc ON nc.oid=co.collnamespace
    LEFT JOIN pg_sequence seq ON seq.seqrelid=CASE WHEN a.attidentity<>'' THEN
      pg_get_serial_sequence(t.qualified,a.attname)::regclass END
)
SELECT concat(
  CASE t.relkind WHEN 'v' THEN
    format('CREATE VIEW %s (%s)%s AS%s%s;', t.qualified,
      (SELECT string_agg(format('%I',attname),', ' ORDER BY attnum) FROM attributes),
      coalesce((SELECT ' WITH (' || string_agg(format('%I = %L',option_name,option_value),', ' ORDER BY option_name) || ')'
        FROM pg_options_to_table(t.reloptions)),''),
      chr(10), regexp_replace(pg_get_viewdef(t.oid,false), ';[[:space:]]*$', ''))
  ELSE
    format('CREATE %sTABLE %s (%s%s%s) USING heap;',
      CASE t.relpersistence WHEN 'u' THEN 'UNLOGGED ' ELSE '' END, t.qualified, chr(10),
      coalesce((SELECT string_agg('  ' || definition, ',' || chr(10) ORDER BY attnum) FROM attributes),''),
      chr(10))
  END,
  (SELECT chr(10) || string_agg(format('ALTER TABLE %s ADD CONSTRAINT %I %s;',t.qualified,k.conname,pg_get_constraintdef(k.oid)),
      chr(10) ORDER BY k.contype='f',k.conname) FROM pg_constraint k WHERE k.conrelid=t.oid),
  (SELECT chr(10) || string_agg(pg_get_indexdef(i.indexrelid)||';', chr(10) ORDER BY i.indexrelid::regclass::text)
     FROM pg_index i WHERE i.indrelid=t.oid AND NOT EXISTS (
       SELECT 1 FROM pg_constraint k WHERE k.conrelid=t.oid AND k.conindid=i.indexrelid AND k.contype IN ('p','u','x'))),
  (SELECT chr(10) || string_agg(concat(pg_get_triggerdef(g.oid, false), ';',
      CASE g.tgenabled
        WHEN 'D' THEN chr(10) || format('ALTER TABLE %s DISABLE TRIGGER %I;',t.qualified,g.tgname)
        WHEN 'R' THEN chr(10) || format('ALTER TABLE %s ENABLE REPLICA TRIGGER %I;',t.qualified,g.tgname)
        WHEN 'A' THEN chr(10) || format('ALTER TABLE %s ENABLE ALWAYS TRIGGER %I;',t.qualified,g.tgname)
      END,
      CASE WHEN obj_description(g.oid,'pg_trigger') IS NOT NULL THEN
        chr(10) || format('COMMENT ON TRIGGER %I ON %s IS %L;',g.tgname,t.qualified,obj_description(g.oid,'pg_trigger'))
      END), chr(10) ORDER BY g.tgname COLLATE "C")
    FROM pg_trigger g WHERE g.tgrelid=t.oid AND NOT g.tgisinternal),
  CASE WHEN obj_description(t.oid,'pg_class') IS NOT NULL THEN chr(10) || format('COMMENT ON %s %s IS %L;',
    CASE t.relkind WHEN 'v' THEN 'VIEW' ELSE 'TABLE' END,t.qualified,obj_description(t.oid,'pg_class')) END,
  (SELECT chr(10) || string_agg(format('COMMENT ON COLUMN %s.%I IS %L;',t.qualified,attname,col_description(t.oid,attnum)),
     chr(10) ORDER BY attnum) FROM attributes WHERE col_description(t.oid,attnum) IS NOT NULL)
) AS ddl FROM target t`
