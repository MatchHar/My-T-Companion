-- Run via psql as the intended Companion login, in the TeslaMate database.
-- Diagnostic only. No roles, grants or database objects are created.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '5s';
SELECT rolsuper AS superuser, rolcreaterole AS creates_roles, rolcreatedb AS creates_databases,
       rolreplication AS replication, rolbypassrls AS bypass_rls,
       has_schema_privilege('public', 'CREATE') AS can_create_in_public
FROM pg_roles WHERE rolname = current_user;

WITH required(name) AS (VALUES ('addresses'), ('car_settings'), ('cars'), ('charges'),
 ('charging_processes'), ('drives'), ('geofences'), ('positions'), ('states')),
objects AS (SELECT name, to_regclass('public.' || name) AS oid FROM required)
SELECT name, oid IS NOT NULL AS present, has_table_privilege(oid, 'SELECT') AS can_read,
       has_table_privilege(oid, 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER') AS extra_privileges
FROM objects ORDER BY name;

SELECT count(*) AS writable_public_relations FROM pg_class c
JOIN pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname='public' AND c.relkind IN ('r','p','v','f')
AND has_table_privilege(c.oid,'INSERT, UPDATE, DELETE, TRUNCATE');
ROLLBACK;
