import { createContext, useContext } from "react";
import { api } from "../api";

export const DealScope = createContext(false);
export const useDeal = () => useContext(DealScope);

// Bind a workflow to its original workspace, even across async navigation.
export const dealAPI: typeof api = (path, options) =>
  api(path.replace(/^\/api\/admin\//, "/api/deal/"), options);

export const useProviderAPI = () => useDeal() ? dealAPI : api;
