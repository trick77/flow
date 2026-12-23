import React from "react";
import ReactDOM from "react-dom/client";

import { App } from "./App";
import "./i18n";
import "./index.css";
import "./phone.css";
import { settleEnterAnimations } from "./motion";
import { AuthGate } from "./shell";
import { RootBoundary } from "./shell/ErrorBoundary";

settleEnterAnimations();

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <RootBoundary>
      <AuthGate>
        <App />
      </AuthGate>
    </RootBoundary>
  </React.StrictMode>,
);
