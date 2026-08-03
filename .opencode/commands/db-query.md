---
description: "Run read-only SQL queries against the vOps SQLite database"
agent: orion
---

Run a read-only SQL query against the vOps SQLite database at ~/.vOps/data/vops.db. Use `sqlite3` or the modernc.org/sqlite CLI. ONLY allow SELECT statements — reject any INSERT, UPDATE, DELETE, DROP, ALTER, or other mutating SQL. Format output as a table. If no query is provided, show the schema (list all tables and their columns). Usage: db-query [SQL]. $ARGUMENTS