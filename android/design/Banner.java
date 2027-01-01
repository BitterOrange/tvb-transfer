import java.awt.*;
import java.awt.font.*;
import java.awt.geom.*;
import java.awt.image.BufferedImage;
import java.io.File;
import java.util.Locale;
import java.util.Map;
import javax.imageio.ImageIO;

/**
 * Writes the TV banner as a vector drawable: the mark, and the two lines of text as outlines.
 * FONTS is a directory with NotoSansCJK-Regular.ttc and Roboto-Regular.ttf. The unit tests leave one
 * in the temporary directory: robolectric-nativeruntime-assets/fonts-.../fonts. Run this in android/:
 *
 * java -Djava.awt.headless=true design/Banner.java FONTS > app/src/main/res/drawable/banner.xml
 *
 * A second argument also writes the banner as a PNG, a third one enlarges that picture.
 */
public class Banner {
    static final FontRenderContext CONTEXT = new FontRenderContext(null, true, true);

    static Font face(File file, String family, float size) throws Exception {
        for (Font font : Font.createFonts(file)) {
            if (font.getPSName().equals(family)) {
                Map<TextAttribute, Object> kerning = Map.of(TextAttribute.KERNING, TextAttribute.KERNING_ON);
                return font.deriveFont(size).deriveFont(kerning);
            }
        }
        throw new IllegalArgumentException("no " + family + " in " + file);
    }

    /** One path for a line of text: left edge x, baseline y, extra space after each glyph. */
    static Path2D line(Font font, String text, double x, double y, double spacing) {
        GlyphVector glyphs = font.layoutGlyphVector(CONTEXT, text.toCharArray(), 0, text.length(), Font.LAYOUT_LEFT_TO_RIGHT);
        Path2D path = new Path2D.Double(Path2D.WIND_NON_ZERO);
        for (int i = 0; i < glyphs.getNumGlyphs(); i++) {
            path.append(glyphs.getGlyphOutline(i, (float) (x + i * spacing), (float) y), false);
        }
        return path;
    }

    static String number(double value) {
        String text = String.format(Locale.ROOT, "%.2f", value);
        text = text.contains(".") ? text.replaceAll("0+$", "").replaceAll("\\.$", "") : text;
        return text.equals("-0") ? "0" : text;
    }

    static String data(Shape shape) {
        StringBuilder out = new StringBuilder();
        double[] c = new double[6];
        for (PathIterator i = shape.getPathIterator(null); !i.isDone(); i.next()) {
            int kind = i.currentSegment(c);
            int count = kind == PathIterator.SEG_CLOSE ? 0 : kind == PathIterator.SEG_QUADTO ? 4 : kind == PathIterator.SEG_CUBICTO ? 6 : 2;
            out.append("MLQCZ".charAt(kind));
            for (int k = 0; k < count; k++) out.append(k == 0 ? "" : " ").append(number(c[k]));
        }
        return out.toString();
    }

    public static void main(String[] args) throws Exception {
        File fonts = new File(args[0]);
        Path2D title = line(face(new File(fonts, "NotoSansCJK-Regular.ttc"), "NotoSansCJKsc-Regular", 38f), "直播桌面", 132, 90, 0);
        Path2D name = line(face(new File(fonts, "Roboto-Regular.ttf"), "Roboto-Regular", 18f), "Live Launcher", 134, 122, 0.04 * 18);
        System.out.print("""
            <?xml version="1.0" encoding="utf-8"?>
            <!-- Written by android/design/Banner.java. Do not edit by hand. -->
            <vector xmlns:android="http://schemas.android.com/apk/res/android"
                xmlns:tools="http://schemas.android.com/tools"
                android:width="320dp" android:height="180dp"
                android:viewportWidth="320" android:viewportHeight="180"
                tools:ignore="VectorPath">
                <path android:fillColor="#FF141413" android:pathData="M0 0h320v180H0z" />
                <path android:fillColor="#FFD97757" android:pathData="M66 58a12 12 0 1 1 0 24a12 12 0 1 1 0-24" />
                <path android:strokeColor="#FFFAF9F5" android:strokeWidth="6" android:strokeLineCap="round"
                    android:pathData="M24 112c10.5-8 17.5-8 28 0s17.5 8 28 0s17.5-8 28 0" />
                <path android:fillColor="#FFFAF9F5" android:pathData="%s" />
                <path android:fillColor="#FFB0AEA5" android:pathData="%s" />
            </vector>
            """.formatted(data(title), data(name)));
        System.err.println("title " + title.getBounds2D() + "\nname " + name.getBounds2D());
        if (args.length > 1) {
            int scale = args.length > 2 ? Integer.parseInt(args[2]) : 1;
            BufferedImage image = new BufferedImage(320 * scale, 180 * scale, BufferedImage.TYPE_INT_RGB);
            Graphics2D g = image.createGraphics();
            g.setRenderingHint(RenderingHints.KEY_ANTIALIASING, RenderingHints.VALUE_ANTIALIAS_ON);
            g.scale(scale, scale);
            g.setColor(new Color(0x141413)); g.fillRect(0, 0, 320, 180);
            g.setColor(new Color(0xD97757)); g.fill(new Ellipse2D.Double(54, 58, 24, 24));
            Path2D tide = new Path2D.Double();
            tide.moveTo(24, 112); tide.curveTo(34.5, 104, 41.5, 104, 52, 112); tide.curveTo(62.5, 120, 69.5, 120, 80, 112); tide.curveTo(90.5, 104, 97.5, 104, 108, 112);
            g.setColor(new Color(0xFAF9F5)); g.setStroke(new BasicStroke(6, BasicStroke.CAP_ROUND, BasicStroke.JOIN_ROUND)); g.draw(tide);
            g.fill(title);
            g.setColor(new Color(0xB0AEA5)); g.fill(name);
            ImageIO.write(image, "png", new File(args[1]));
        }
    }
}
