//! SQLite keeps a process-wide memory counter that every allocation updates under one lock. Eight test threads that each open and migrate
//! their own database spend most of their time waiting for it, so the test process turns the counter off before any connection exists.
//! The daemon itself keeps SQLite's default.

use std::ffi::c_int;

const SQLITE_CONFIG_MEMSTATUS: c_int = 9;

extern "C" {
    fn sqlite3_config(option: c_int, ...) -> c_int;
}

extern "C" fn disable_memory_counter() {
    unsafe { sqlite3_config(SQLITE_CONFIG_MEMSTATUS, 0 as c_int) };
}

#[used]
#[link_section = ".init_array"]
static DISABLE_MEMORY_COUNTER: extern "C" fn() = disable_memory_counter;

#[tokio::test]
async fn the_memory_counter_is_off() {
    extern "C" {
        fn sqlite3_memory_used() -> i64;
    }
    let pool = sqlx::SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::query("CREATE TABLE t (x)").execute(&pool).await.unwrap();
    assert_eq!(unsafe { sqlite3_memory_used() }, 0);
    pool.close().await;
}
