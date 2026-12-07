use std::path::PathBuf;
use std::time::{Duration, Instant};

use am_base::db::{begin_write, open_with};
use anyhow::{anyhow, Context, Result};

fn error_code(err: &sqlx::Error) -> String {
    match err {
        sqlx::Error::Database(db) => db.code().map(|c| c.into_owned()).unwrap_or_default(),
        _ => String::new(),
    }
}

#[tokio::main]
async fn main() -> Result<()> {
    let mut args = std::env::args().skip(1);
    let path = PathBuf::from(args.next().ok_or_else(|| anyhow!("usage: p2_write_stress <db> <seconds> <tag>"))?);
    let seconds: u64 = args.next().unwrap_or_else(|| "10".into()).parse().context("seconds")?;
    let tag = args.next().unwrap_or_else(|| "rust".into());

    let pool = open_with(&path, &[]).await?;
    let started = Instant::now();
    let (mut ok, mut busy, mut other) = (0u64, 0u64, 0u64);
    let mut i = 0u64;
    while started.elapsed() < Duration::from_secs(seconds) {
        let key = format!("{tag}-{i}");
        let attempt: Result<(), sqlx::Error> = async {
            let mut tx = begin_write(&pool).await?;
            let _: i64 = sqlx::query_scalar("SELECT count(*) FROM quota_cache").fetch_one(&mut *tx).await?;
            sqlx::query("INSERT INTO quota_cache (key, quota_json, updated_at) VALUES (?, '{}', ?)")
                .bind(&key)
                .bind(i.to_string())
                .execute(&mut *tx)
                .await?;
            tx.commit().await
        }
        .await;
        match attempt {
            Ok(()) => ok += 1,
            Err(err) => {
                let code = error_code(&err);
                if code == "5" || code == "517" {
                    busy += 1;
                } else {
                    other += 1;
                }
                eprintln!("{key} code={code:?} {err}");
            }
        }
        i += 1;
    }
    pool.close().await;
    println!("{}", serde_json::json!({ "tag": tag, "ok": ok, "busy": busy, "other": other }));
    Ok(())
}
