use std::ffi::OsStr;
use std::fs::File;
use std::io;
use std::path::Path;

use crate::trusted_open::BoundEntry;

macro_rules! unavailable {
    ($($vis:vis fn $name:ident($($param:ident: $type:ty),*) -> $result:ty;)*) => {
        $(
            $vis fn $name($($param: $type),*) -> io::Result<$result> {
                Err(super::unsupported("handle-relative filesystem"))
            }
        )*
    };
}

unavailable! {
    pub(crate) fn create_bound_dirs(_base: &Path, _components: &[&OsStr]) -> File;
    pub fn create_private_bound_dirs(_base: &Path, _components: &[&OsStr]) -> File;
    pub fn write_new_file_in(_dir: &File, _name: &OsStr, _data: &[u8]) -> ();
    pub fn create_new_file_in(_dir: &File, _name: &OsStr, _mode: u32) -> File;
    pub fn rename_in(_dir: &File, _old: &OsStr, _new: &OsStr) -> ();
    pub(crate) fn rename_between(_from_dir: &File, _old: &OsStr, _to_dir: &File, _new: &OsStr) -> ();
    pub(crate) fn entry_exists_in(_dir: &File, _name: &OsStr) -> bool;
    pub fn unlink_in(_dir: &File, _name: &OsStr) -> ();
    pub fn link_in(_dir: &File, _old: &OsStr, _new: &OsStr) -> ();
    pub fn rename_noreplace_in(_dir: &File, _old: &OsStr, _new: &OsStr) -> ();
    pub fn open_dir_entry_in(_dir: &File, _name: &OsStr) -> File;
    pub fn create_dir_entry_in(_dir: &File, _name: &OsStr, _mode: u32) -> File;
    pub fn make_new_dir_in(_dir: &File, _name: &OsStr, _mode: u32) -> File;
    pub fn remove_tree_in(_dir: &File, _name: &OsStr) -> ();
    pub(crate) fn open_dir(_path: &Path) -> File;
    pub fn open_bound_dir(_base: &Path, _components: &[&OsStr], _owner_uid: Option<u32>) -> File;
    pub fn open_bound_file(_base: &Path, _components: &[&OsStr], _owner_uid: Option<u32>) -> File;
    pub fn open_entry_in(_dir: &File, _name: &OsStr) -> File;
    pub fn read_dir_bound(_dir: &File) -> Vec<BoundEntry>;
}

pub fn read_dir_bound_while<F>(_dir: &File, _visit: F) -> io::Result<bool>
where
    F: FnMut(BoundEntry) -> bool,
{
    Err(super::unsupported("handle-relative filesystem"))
}
