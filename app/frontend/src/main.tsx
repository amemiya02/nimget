import React from "react";
import ReactDOM from "react-dom/client";
import App from "./App";
import { applyTheme, isMac, loadTheme } from "./theme";
import "@fontsource-variable/geist/wght.css";
import "./styles.css";

applyTheme(loadTheme());
document.documentElement.classList.toggle("mac", isMac);

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <App />
  </React.StrictMode>,
);
