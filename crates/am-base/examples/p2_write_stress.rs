use std::io::Write;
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

fn percentile_ms(sorted: &[Duration], p: f64) -> f64 {
    if sorted.is_empty() {
        return 0.0;
    }
    let rank = ((p * sorted.len() as f64).ceil() as usize).clamp(1, sorted.len());
    sorted[rank - 1].as_secs_f64() * 1000.0
}

#[tokio::main]
async fn main() -> Result<()> {
    let mut args = std::env::args().skip(1);
    let path = PathBuf::from(args.next().ok_or_else(|| anyhow!("usage: p2_write_stress <db> <seconds> <tag> [interval_ms]"))?);
    let seconds: u64 = args.next().unwrap_or_else(|| "10".into()).parse().context("seconds")?;
    let tag = args.next().unwrap_or_else(|| "rust".into());
    let interval = Duration::from_millis(args.next().unwrap_or_else(|| "0".into()).parse().context("interval_ms")?);

    let pool = open_with(&path, &[]).await?;
    println!("ready");
    std::io::stdout().flush()?;

    let started = Instant::now();
    let (mut ok, mut busy, mut other) = (0u64, 0u64, 0u64);
    let mut latencies: Vec<Duration> = Vec::new();
    let mut i = 0u64;
    while started.elapsed() < Duration::from_secs(seconds) {
        let key = format!("{tag}-{i}");
        let attempt_started = Instant::now();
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
        latencies.push(attempt_started.elapsed());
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
        if !interval.is_zero() {
            tokio::time::sleep(interval).await;
        }
    }
    pool.close().await;
    latencies.sort();
    let max_ms = latencies.last().map(|d| d.as_secs_f64() * 1000.0).unwrap_or(0.0);
    println!(
        "{}",
        serde_json::json!({
            "tag": tag,
            "ok": ok,
            "busy": busy,
            "other": other,
            "p50_ms": percentile_ms(&latencies, 0.50),
            "p95_ms": percentile_ms(&latencies, 0.95),
            "max_ms": max_ms,
        })
    );
    Ok(())
}
