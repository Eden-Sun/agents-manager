#![allow(dead_code, unused_imports, unused_variables, unused_mut)]

mod protocol {
    use serde::{Deserialize, Serialize};
    use serde_json::Value;

    #[derive(Clone, Debug, Default, Serialize, Deserialize)]
    #[serde(default)]
    pub struct Message {
        pub role: String,
        pub content: Value,
    }

    #[derive(Clone, Debug, Default, Serialize, Deserialize)]
    #[serde(default)]
    pub struct Response {
        pub id: String,
        pub model: String,
        pub content: Vec<Value>,
        pub stop_reason: String,
        pub usage: Value,
    }

    #[derive(Clone, Debug, Default, Serialize, Deserialize)]
    #[serde(default)]
    pub struct Options {
        pub model: String,
        pub effort: String,
        pub fast: bool,
        pub max_tokens: u32,
        pub compact_at_input_tokens: u32,
        pub clear_tool_uses_at_input_tokens: u32,
        pub clear_tool_uses_keep: u32,
        pub clear_tool_uses_clear_at_least: u32,
        pub cache_ttl_1h: bool,
        pub web_search: bool,
        pub web_fetch: bool,
    }
}

mod quote {
    use super::protocol::{Message, Options, Response};
    use serde_json::Value;

    #[derive(Clone, Copy, Debug, PartialEq, Eq)]
    pub enum QuoteError {
        InvalidRequest,
        UntrustedUsage,
    }

    pub struct ReservationQuote {
        pub reserved_microusd: i64,
        pub pricing_version: String,
    }

    pub struct UsageQuote {
        pub estimated_microusd: i64,
        pub actual_speed: Option<&'static str>,
    }

    pub trait QuoteProvider {}

    #[derive(Clone)]
    pub struct RequestEnvelope {
        pub body: Value,
        pub messages: Vec<Message>,
        pub previous: Option<Response>,
        pub options: Options,
        pub speed: String,
    }

    impl RequestEnvelope {
        pub fn body(&self) -> Value {
            self.body.clone()
        }
        pub fn messages(&self) -> &[Message] {
            &self.messages
        }
        pub fn previous_response(&self) -> Option<&Response> {
            self.previous.as_ref()
        }
        pub fn options(&self) -> &Options {
            &self.options
        }
        pub fn speed(&self) -> &str {
            &self.speed
        }
    }
}

mod sse {
    #[derive(Clone, Debug, Default)]
    pub struct StreamProgress {
        pub text_tail: String,
        pub generated_chars: usize,
        pub other_bytes: usize,
        pub input_tokens: u64,
        pub output_tokens: u64,
        pub cache_read_tokens: u64,
        pub cache_creation_tokens: u64,
        pub speed: Option<String>,
    }
}

mod db {
    pub fn parse_ts(s: &str) -> Option<chrono::DateTime<chrono::Utc>> {
        chrono::DateTime::parse_from_rfc3339(s).ok().map(|t| t.with_timezone(&chrono::Utc))
    }
}

mod api_bot {
    pub mod openai {
        pub mod pricing {
            #[derive(Debug)]
            pub struct PriceTable {
                pub input: u64,
                pub cache_write: u64,
                pub cache_read: u64,
                pub output: u64,
                pub long_context_over: u64,
            }

            static PROBE_TABLE: PriceTable = PriceTable {
                input: 250_000,
                cache_write: 312_500,
                cache_read: 25_000,
                output: 2_000_000,
                long_context_over: 272_000,
            };

            pub fn price_table(model: &str) -> Option<&'static PriceTable> {
                (model == "probe-openai").then_some(&PROBE_TABLE)
            }
        }
    }
}

mod pricing_under_test {
    include!(concat!(env!("OUT_DIR"), "/pricing_src.rs"));
    include!("probe_pricing.rs");
}

mod timeline_under_test {
    include!(concat!(env!("OUT_DIR"), "/timeline_src.rs"));
    include!("probe_timeline.rs");
}

fn main() {
    let manifest = std::path::Path::new(env!("CARGO_MANIFEST_DIR"));
    let core = manifest.join("../..");
    let pricing = serde_json::json!({ "cases": pricing_under_test::cases() });
    let timeline = serde_json::json!({ "cases": timeline_under_test::cases() });
    std::fs::write(
        core.join("pricing/testdata/pricing_golden.json"),
        serde_json::to_string_pretty(&pricing).unwrap() + "\n",
    )
    .unwrap();
    std::fs::write(
        core.join("timeline/testdata/timeline_golden.json"),
        serde_json::to_string_pretty(&timeline).unwrap() + "\n",
    )
    .unwrap();
}
