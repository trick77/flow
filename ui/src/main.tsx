import React from "react";
import ReactDOM from "react-dom/client";

import { App } from "./App";
import "./i18n";
import "./index.css";
import { AuthGate } from "./shell";
import { RootBoundary } from "./shell/ErrorBoundary";

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <RootBoundary>
      <AuthGate>
        <App />
      </AuthGate>
    </RootBoundary>
  </React.StrictMode>,
);
