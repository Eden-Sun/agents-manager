use am_base::capture::claude::PARSER;
use am_base::capture::Capture;
use serde_json::json;

fn main() {
    let dir = std::env::args().nth(1).expect("fixture dir");
    let mut names: Vec<String> = std::fs::read_dir(&dir)
        .expect("read dir")
        .map(|e| e.expect("entry").file_name().into_string().expect("utf8 name"))
        .filter(|n| n.starts_with("claude") && n.ends_with(".txt"))
        .collect();
    names.sort();
    let mut out = Vec::new();
    for name in names {
        let text = std::fs::read_to_string(format!("{dir}/{name}")).expect("read fixture");
        let noise: Vec<bool> = text.lines().map(|l| PARSER.noise_line(l)).collect();
        out.push(json!({
            "file": name,
            "still_busy": PARSER.still_busy(&text),
            "awaits_input": PARSER.awaits_input(&text),
            "extract_reply": PARSER.extract_reply(&text),
            "activity": PARSER.activity(&text),
            "noise": noise,
        }));
    }
    println!("{}", serde_json::to_string_pretty(&out).expect("json"));
}
