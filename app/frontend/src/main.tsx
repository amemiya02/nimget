import React from "react";
import ReactDOM from "react-dom/client";
import App from "./App";
import { applyDensity, applyTheme, loadDensity, loadTheme } from "./theme";
import "@fontsource-variable/geist/wght.css";
import "./styles.css";

applyTheme(loadTheme());
applyDensity(loadDensity());
if (navigator.userAgent.includes("Mac")) document.documentElement.classList.add("mac");

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <App />
  </React.StrictMode>,
);
