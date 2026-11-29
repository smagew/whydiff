import './bridge.js' // window.api under Wails (a no-op under Electron, whose preload defines it)
import React from 'react'
import { createRoot } from 'react-dom/client'
import App from './App.jsx'

createRoot(document.getElementById('root')).render(<App />)
