try:
    home, directory = open_home()
    try:
        shell = "zsh" if os.environ.get("SHELL", "").endswith("/zsh") else "bash"
        _, data = read_rc(directory, ".zshrc" if shell == "zsh" else ".bashrc")
        print("AM_SYNC home " + home)
        print("AM_SYNC shell " + shell)
        emit_aliases(data.decode("utf-8", "surrogateescape").split("\n"))
        print("AM_SYNC end")
    finally:
        os.close(directory)
except (OSError, Refused):
    sys.exit(1)
