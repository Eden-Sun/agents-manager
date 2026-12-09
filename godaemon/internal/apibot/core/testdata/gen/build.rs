use std::fs;
use std::path::PathBuf;

fn filter(src: &str, block_starts: &[&str]) -> String {
    let mut out = String::new();
    let mut skipping = false;
    for line in src.lines() {
        if line == "#[cfg(test)]" {
            break;
        }
        if skipping {
            if line == "}" {
                skipping = false;
            }
            continue;
        }
        if line.starts_with("//!") || line == "use sqlx::SqlitePool;" {
            continue;
        }
        if block_starts.iter().any(|s| line.starts_with(s)) {
            skipping = true;
            continue;
        }
        out.push_str(line);
        out.push('\n');
    }
    out
}

fn main() {
    let manifest = PathBuf::from(std::env::var("CARGO_MANIFEST_DIR").unwrap());
    let root = manifest.join("../../../../../..");
    let api_bot = root.join("daemon/src/api_bot");
    let out_dir = PathBuf::from(std::env::var("OUT_DIR").unwrap());
    let jobs = [
        ("pricing.rs", "pricing_src.rs", vec!["impl QuoteProvider for DirectGlobal {"]),
        ("timeline.rs", "timeline_src.rs", vec!["pub async fn get_turn_timeline("]),
    ];
    for (src_name, out_name, blocks) in jobs {
        let src_path = api_bot.join(src_name);
        println!("cargo:rerun-if-changed={}", src_path.display());
        let src = fs::read_to_string(&src_path).unwrap();
        fs::write(out_dir.join(out_name), filter(&src, &blocks)).unwrap();
    }
    println!("cargo:rerun-if-changed=build.rs");
}
