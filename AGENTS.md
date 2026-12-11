# Repository Guidelines

## Project Structure

The DR500 desktop controller lives in two root-level modules. Edit `SignalControlHost.py` for PyQt5 widgets, TCP transport, and device-response handling. Edit `signal_control_protocol.py` for frame encoding, stream parsing, and payload validation. Keep protocol logic independent of Qt so it can be tested without a display or a device.

The root also holds two device diagrams, `device-framework-wide-final.png` and `device-logic-wide.png`, and two reference documents, `宽频功放数字源3.0.docx` and `特殊信号数字源.docx`.

## Local Development

Run these commands from the repository root. The application runs directly from source.

```sh
python3 -m venv .venv
source .venv/bin/activate
python3 -m pip install PyQt5
python3 SignalControlHost.py
```

## Coding Style

Use four-space indentation, `snake_case` for functions and methods, `PascalCase` for classes, and uppercase names for constants. Preserve Qt override names such as `closeEvent`. Include units in parameter names such as `center_mhz` and `offset_khz`. Match the existing Chinese wording when editing operator-facing labels and errors. The project has no configured formatter or linter.

## Testing

For a GUI startup check, run the following command in the activated environment. It opens the window offscreen and exits automatically without connecting to hardware.

```sh
QT_QPA_PLATFORM=offscreen SIGNAL_HOST_SMOKE_TEST=1 python3 SignalControlHost.py
```

There is no checked-in test suite or coverage target. For parser changes, test with in-memory frames. Split a frame across two calls to `FrameStreamParser.feed()` and check that it emits the frame only after the second call. Also check that two frames delivered together are both returned.

## Commits and Pull Requests

This checkout has no Git history to establish a commit convention. Use a short, imperative subject that names the affected behavior. In a pull request, describe what changed and which checks you ran. For UI changes, include a screenshot of the affected controls. For protocol changes, include a sample frame and the expected decoding.
