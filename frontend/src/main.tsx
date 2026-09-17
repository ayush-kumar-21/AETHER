/// Aether — Allied Empathy & Transcendent Human Elevation Resource.
///
/// The entry point. Everything drawn inside the window starts here; the window
/// itself — transparency, level, which of the two shapes it is in — is driven
/// from `window.ts` through `@tauri-apps/api`. The engine is Go and runs as a
/// child process; see `backend.ts` and `backend/cmd/aether`.

import { render } from "solid-js/web";

import { App } from "./App";
import "./styles.css";

const root = document.getElementById("root");
if (!root) throw new Error("index.html has no #root to mount into");

render(() => <App />, root);
