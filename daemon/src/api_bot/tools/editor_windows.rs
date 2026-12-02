use std::path::Path;

pub struct Editor;

impl Editor {
    pub fn new(_root: &Path) -> Result<Self, String> {
        Err(am_base::platform::unsupported("API bot trusted workspace editor").to_string())
    }

    pub fn execute(&self, _input: &serde_json::Value) -> Result<String, String> {
        Err(am_base::platform::unsupported("API bot trusted workspace editor").to_string())
    }
}
