# openfmr.org

A static page: no build step, no JavaScript, and nothing loaded from other companies. To see it, open `index.html`.

To publish, upload everything here except this file to `public_html` on the web host, with cPanel's File Manager or SFTP (the host does not allow SSH commands). Send `index.html` last. Leave the host's own files there, such as `.htaccess`, alone. The host can keep showing the old page for a minute or so. After changing `style.css`, raise the number in `style.css?v=2` in `index.html`, so browsers load the new one.

Keep the claims true: when a feature is finished, move it out of "What is not ready". The typeface is Figtree, under the licence in `fonts/OFL.txt`.
